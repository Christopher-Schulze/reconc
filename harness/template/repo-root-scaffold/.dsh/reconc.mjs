// Managed by reconc. Project-local DeepSeek Harness policy extension.
// Go owns policy decisions; this extension maps them to native host events.

import { spawn } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { realpathSync } from 'node:fs'
import { dirname, isAbsolute, join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

const repo = realpathSync(join(dirname(fileURLToPath(import.meta.url)), '..'))
const routeBudgets = {"dsh-post-tool-use":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"dsh-post-tool-use-failure":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"dsh-pre-tool-use":{"timeoutMilliseconds":10000,"maxOutputBytes":8192,"errorPolicy":"block","timeoutPolicy":"block"},"dsh-session-start":{"timeoutMilliseconds":5000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow"},"dsh-stop":{"timeoutMilliseconds":30000,"maxOutputBytes":8192,"errorPolicy":"allow","timeoutPolicy":"allow","maxContinuations":1}}
const decoder = new TextDecoder('utf-8', { fatal: true })
const maxFrameBytes = 128 * 1024
const maxRequestBytes = 64 * 1024 * 1024 + 64 * 1024
const maxQueuedBytes = 128 * 1024 * 1024
const maxPendingCalls = 512
const diagnosticWindowMilliseconds = 30000

const text = (value, fallback) => typeof value === 'string' && value.trim() ? value.trim() : fallback

const workerCommand = () => {
  const wrapper = join(repo, 'tools/reconc/bin/hook')
  return process.platform === 'win32'
    ? ['sh', wrapper, '__worker_v1__', repo]
    : [wrapper, '__worker_v1__', repo]
}

const isRepoDirectory = (cwd) => {
  if (typeof cwd !== 'string' || !isAbsolute(cwd)) return false
  try {
    const path = relative(repo, realpathSync(cwd))
    return path !== '..' && !path.startsWith('../') && !path.startsWith('..\\') && !isAbsolute(path)
  } catch {
    return undefined
  }
}

const executionIdentity = (exec) => {
  const agent = exec.agent
  const header = agent?.session?.header
  if (!header || typeof header.cwd !== 'string' || !isAbsolute(header.cwd)) return undefined
  if (typeof header.id !== 'string' || !header.id || typeof agent.id !== 'string' || !agent.id ||
      typeof exec.callId !== 'string' || !exec.callId || typeof exec.rootCallId !== 'string' || !exec.rootCallId ||
      typeof exec.token !== 'symbol' || (exec.parent !== undefined && typeof exec.parent !== 'symbol')) return undefined
  if (typeof exec.name !== 'string' || !exec.name || !exec.arguments || typeof exec.arguments !== 'object' ||
      !Object.isFrozen(exec.arguments) || !exec.signal || typeof exec.signal.addEventListener !== 'function') return undefined
  return {
    agent,
    agentId: agent.id,
    session: header.id,
    cwd: header.cwd,
    call: exec.callId,
    rootCall: exec.rootCallId,
    token: exec.token,
    parent: exec.parent,
    name: exec.name,
    arguments: exec.arguments,
    signal: exec.signal,
  }
}

const jsonBytes = (value, limit, depth = 0, ancestors = new Set()) => {
  const check = size => {
    if (size > limit) throw new Error('Reconc worker request exceeds its byte budget')
    return size
  }
  if (depth > 32) throw new Error('Reconc worker request exceeds its depth limit')
  if (value == null) return check(4)
  if (typeof value === 'boolean') return check(value ? 4 : 5)
  if (typeof value === 'number' && Number.isFinite(value)) return check(JSON.stringify(value).length)
  if (typeof value === 'string') {
    let size = check(2 + value.length)
    for (let i = 0; i < value.length; i++) {
      const code = value.charCodeAt(i)
      if (code === 34 || code === 92) size++
      else if (code < 32) size += [8, 9, 10, 12, 13].includes(code) ? 1 : 5
      else if (code >= 0x80 && code <= 0x7ff) size++
      else if (code >= 0xd800 && code <= 0xdbff && value.charCodeAt(i + 1) >= 0xdc00 && value.charCodeAt(i + 1) <= 0xdfff) { size += 2; i++ }
      else if (code >= 0xd800 && code <= 0xdfff) size += 5
      else if (code > 0x7ff) size += 2
      check(size)
    }
    return size
  }
  if (typeof value !== 'object' || ancestors.has(value)) throw new Error('Reconc worker request is not JSON data')
  const array = Array.isArray(value)
  if (![array ? Array.prototype : Object.prototype, null].includes(Object.getPrototypeOf(value))) throw new Error('Reconc worker request is not plain JSON data')
  const customJSON = Object.getOwnPropertyDescriptor(value, 'toJSON')
  if ((customJSON && (!Object.hasOwn(customJSON, 'value') || typeof customJSON.value === 'function')) ||
      (!customJSON && 'toJSON' in value)) throw new Error('Reconc worker request contains a serialization hook')
  ancestors.add(value)
  let size = check(2), count = 0
  const add = (key, element) => {
    if (count++) size = check(size + 1)
    if (!array) size = check(size + jsonBytes(key, limit - size, depth + 1, ancestors) + 1)
    size = check(size + jsonBytes(element, limit - size, depth + 1, ancestors))
  }
  if (array) {
    for (let index = 0; index < value.length; index++) {
      const property = Object.getOwnPropertyDescriptor(value, String(index))
      if (property && !Object.hasOwn(property, 'value')) throw new Error('Reconc worker request contains an accessor')
      add('', property?.value ?? null)
    }
  } else {
    for (const key in value) {
      if (!Object.hasOwn(value, key)) continue
      const property = Object.getOwnPropertyDescriptor(value, key)
      if (!Object.hasOwn(property, 'value')) throw new Error('Reconc worker request contains an accessor')
      if (property.value !== undefined) add(key, property.value)
    }
  }
  ancestors.delete(value)
  return size
}

class WorkerTransport {
  constructor(report = () => {}) {
    this.report = report
    this.child = undefined
    this.pending = undefined
    this.buffer = Buffer.alloc(0)
    this.queue = []
    this.active = undefined
    this.processing = undefined
    this.queued = 0
    this.queuedBytes = 0
    this.nextId = 0
    this.closed = false
  }

  fail(reason, child = this.child) {
    if (child !== this.child) return
    const pending = this.pending
    this.pending = undefined
    if (pending) {
      clearTimeout(pending.timer)
      pending.signal?.removeEventListener('abort', pending.abort)
      pending.reject(reason)
    }
    this.child = undefined
    this.buffer = Buffer.alloc(0)
    if (child) {
      child.stdin.destroy()
      child.kill('SIGKILL')
    }
  }

  receive(chunk, child = this.child) {
    if (child !== this.child) return
    this.buffer = Buffer.concat([this.buffer, chunk])
    if (this.buffer.length > maxFrameBytes) {
      this.fail(new Error('Reconc worker response exceeded its frame limit'))
      return
    }
    const newline = this.buffer.indexOf(10)
    if (newline < 0) return
    const frame = this.buffer.subarray(0, newline)
    this.buffer = this.buffer.subarray(newline + 1)
    if (this.buffer.length !== 0) {
      this.fail(new Error('Reconc worker emitted unsolicited frames'))
      return
    }
    const pending = this.pending
    if (!pending) {
      this.fail(new Error('Reconc worker emitted an unsolicited response'))
      return
    }
    let response
    try {
      response = JSON.parse(decoder.decode(frame))
      if (!response || typeof response !== 'object' || Array.isArray(response) ||
          response.format_version !== 1 || response.type !== pending.type || response.id !== pending.id ||
          !Number.isSafeInteger(response.code) || response.code < 0 || response.code > 255 ||
          (response.stdout !== undefined && typeof response.stdout !== 'string') ||
          (response.stderr !== undefined && typeof response.stderr !== 'string') ||
          (response.error !== undefined && typeof response.error !== 'string') ||
          Object.keys(response).some(key => !['format_version', 'type', 'id', 'code', 'stdout', 'stderr', 'error'].includes(key))) {
        throw new Error('Reconc worker response contract drifted')
      }
    } catch (error) {
      this.fail(error)
      return
    }
    this.pending = undefined
    clearTimeout(pending.timer)
    pending.signal?.removeEventListener('abort', pending.abort)
    pending.resolve(response)
  }

  exchange(type, fields, milliseconds, signal, responseType = 'response') {
    const id = `${type}-${++this.nextId}`
    const frame = JSON.stringify({ format_version: 1, type, id, ...fields }) + '\n'
    return this.send(frame, id, milliseconds, signal, responseType)
  }

  send(frame, id, milliseconds, signal, responseType = 'response') {
    if (!this.child || this.pending) return Promise.reject(new Error('Reconc worker is unavailable or busy'))
    if (signal?.aborted) return Promise.reject(new Error('Reconc worker request canceled'))
    const child = this.child
    return new Promise((resolve, reject) => {
      const abort = () => this.fail(new Error('Reconc worker request canceled'), child)
      const timer = setTimeout(() => this.fail(new Error('Reconc worker request timed out'), child), milliseconds)
      this.pending = { id, type: responseType, signal, abort, timer, resolve, reject }
      signal?.addEventListener('abort', abort, { once: true })
      child.stdin.write(frame, error => {
        if (error) this.fail(error, child)
      })
    })
  }

  async start(signal, milliseconds = 2500) {
    if (this.closed) throw new Error('Reconc DSH extension is disposing')
    if (signal?.aborted) throw new Error('Reconc worker request canceled')
    if (this.child) return
    const [binary, ...args] = workerCommand()
    const child = spawn(binary, args, { cwd: repo, stdio: ['pipe', 'pipe', 'pipe'] })
    this.child = child
    this.buffer = Buffer.alloc(0)
    child.stdout.on('data', chunk => this.receive(chunk, child))
    child.stdout.on('error', error => this.fail(error, child))
    child.stdin.on('error', error => this.fail(error, child))
    // The wrapper names a missing binary and how to install it on stderr.
    let diagnostic = ''
    child.stderr.on('data', chunk => { diagnostic = (diagnostic + chunk).slice(0, 2048) })
    child.stderr.on('error', error => this.fail(error, child))
    child.on('error', error => this.fail(error, child))
    const ended = () => this.fail(new Error(text(diagnostic, 'Reconc worker exited')), child)
    child.on('close', ended)
    child.on('exit', () => this.pending ? setTimeout(ended, 100) : ended())
    const response = await this.exchange('ping', {}, milliseconds, signal)
    if (response.code !== 0 || response.stdout || response.stderr || response.error) {
      this.fail(new Error('Reconc worker handshake was not clean'))
      throw new Error('Reconc worker handshake was not clean')
    }
  }

  run(event, payload, signal, deadlineLimit = Infinity) {
    if (this.closed) return Promise.reject(new Error('Reconc DSH extension is disposing'))
    if (signal?.aborted) return Promise.reject(new Error('Reconc worker request canceled'))
    if (this.queued >= maxPendingCalls) return Promise.reject(new Error('Reconc DSH worker queue is full'))
    if (!Object.hasOwn(routeBudgets, event)) return Promise.reject(new Error('Unknown Reconc DSH worker event'))
    const deadline = Math.min(deadlineLimit, performance.now() + routeBudgets[event].timeoutMilliseconds)
    const id = `request-${++this.nextId}`
    let frame, bytes
    try {
      const request = { format_version: 1, type: 'request', id, event, repo, payload }
      bytes = jsonBytes(request, Math.min(maxRequestBytes, maxQueuedBytes - this.queuedBytes) - 1, -1) + 1
      frame = JSON.stringify(request) + '\n'
    } catch (error) {
      return Promise.reject(error)
    }
    if (performance.now() >= deadline) return Promise.reject(new Error('Reconc worker admission timed out'))
    this.queued++
    this.queuedBytes += bytes
    return new Promise((resolve, reject) => {
      const entry = { id, event, frame, bytes, deadline, signal, resolve, reject, controller: new AbortController(), done: false }
      entry.abort = () => this.finish(entry, new Error('Reconc worker request canceled'))
      entry.timer = setTimeout(() => this.finish(entry, new Error('Reconc worker request timed out')), deadline - performance.now())
      signal?.addEventListener('abort', entry.abort, { once: true })
      this.queue.push(entry)
      this.pump()
    })
  }

  finish(entry, error, output) {
    if (entry.done) return
    entry.done = true
    clearTimeout(entry.timer)
    entry.signal?.removeEventListener('abort', entry.abort)
    const index = this.queue.indexOf(entry)
    if (index >= 0) this.queue.splice(index, 1)
    this.queued--
    this.queuedBytes -= entry.bytes
    entry.frame = ''
    if (error) {
      entry.controller.abort()
      entry.reject(error)
    } else entry.resolve(output)
  }

  pump() {
    if (this.processing || this.closed) return
    this.processing = this.drain().finally(() => {
      this.processing = undefined
      if (this.queue.length && !this.closed) this.pump()
    })
  }

  async drain() {
    while (this.queue.length && !this.closed) {
      // Passive observations may wait behind policy decisions, never vice versa.
      const urgent = this.queue.findIndex(entry => !entry.event.startsWith('dsh-post-'))
      const [entry] = this.queue.splice(Math.max(0, urgent), 1)
      this.active = entry
      try {
        await this.start(entry.controller.signal, Math.max(1, entry.deadline - performance.now()))
        const response = await this.send(entry.frame, entry.id, Math.max(1, entry.deadline - performance.now()), entry.controller.signal)
        if (response.error || response.code !== 0) throw new Error(text(response.error || response.stderr, `Reconc ${entry.event} failed`))
        if (response.stderr) this.report(entry.event, response.stderr)
        this.finish(entry, undefined, response.stdout || '')
      } catch (error) {
        this.finish(entry, error)
      } finally {
        this.active = undefined
      }
    }
  }

  async close() {
    this.closed = true
    const reason = new Error('Reconc DSH extension disposed')
    for (const entry of [...this.queue]) this.finish(entry, reason)
    if (this.active) this.finish(this.active, reason)
    await this.processing
    if (this.child) {
      try { await this.exchange('shutdown', {}, 200, undefined, 'shutdown') } catch {}
    }
    this.fail(new Error('Reconc DSH extension disposed'))
  }
}

class DSHDiagnostics {
  constructor(write = message => process.stderr.write(message), now = () => performance.now()) {
    this.write = write
    this.now = now
    this.seen = new Map()
    this.examples = []
    this.windowStarted = now()
    this.sent = 0
    this.repeats = 0
    this.overflow = 0
    this.timer = undefined
    this.closed = false
  }

  report(kind, reason) {
    if (this.closed) return
    if (this.now() - this.windowStarted >= diagnosticWindowMilliseconds) this.flush()
    const raw = text(reason, 'evaluation unavailable')
    const key = createHash('sha256').update(kind).update('\0').update(raw).digest('hex')
    const repeated = this.seen.has(key)
    this.seen.delete(key)
    this.seen.set(key, true)
    if (this.seen.size > 256) this.seen.delete(this.seen.keys().next().value)
    if (repeated) this.repeats = Math.min(Number.MAX_SAFE_INTEGER, this.repeats + 1)
    else {
      const message = raw.replace(/[\x00-\x1f\x7f-\x9f]/g, ' ').slice(0, 2048)
      if (this.sent < 16) {
        this.sent++
        this.write(`reconc dsh (${kind}): ${message}\n`)
        return
      }
      this.overflow = Math.min(Number.MAX_SAFE_INTEGER, this.overflow + 1)
      if (this.examples.length === 4) this.examples.shift()
      this.examples.push(`${kind}: ${message.slice(0, 256)}`)
    }
    if (!this.timer) this.timer = setTimeout(() => this.flush(), Math.max(1, diagnosticWindowMilliseconds - (this.now() - this.windowStarted)))
  }

  flush() {
    clearTimeout(this.timer)
    this.timer = undefined
    if (this.repeats || this.overflow) {
      const examples = this.examples.length ? `; latest overflow examples: ${this.examples.join(' | ')}` : ''
      this.write(`reconc dsh summary: ${this.repeats} repeats coalesced; ${this.overflow} new findings exceeded the output budget${examples}\n`)
    }
    this.repeats = 0
    this.overflow = 0
    this.sent = 0
    this.examples = []
    this.windowStarted = this.now()
  }

  close() {
    if (this.closed) return
    this.closed = true
    this.flush()
    this.seen.clear()
  }
}

export const inject = ['tools', 'systemPrompt']

export function apply(ctx) {
  const started = new Map()
  const continued = new WeakMap()
  const observations = new Set()
  let disposing = false
  let observationOverloadReported = false
  let sessionWaiters = 0

  const statefulBash = () => {
    if (typeof ctx.registry?.values !== 'function') return true
    for (const runtime of ctx.registry.values()) {
      if (runtime.name === 'tool-bash-persistent' && runtime.fibers?.length) return true
    }
    return false
  }

  const diagnostics = new DSHDiagnostics()
  const report = (kind, reason) => {
    if (disposing) return
    diagnostics.report(kind, reason)
  }
  const transport = new WorkerTransport(report)
  // A Stop gate may run policy scripts for many seconds. Tool calls of other
  // agents do not wait for it, because it has a worker of its own.
  const stopTransport = new WorkerTransport(report)

  const startSession = (identity) => {
    let pending = started.get(identity.session)
    if (!pending) {
      if (started.size >= maxPendingCalls) return Promise.reject(new Error('Reconc DSH session capacity exceeded'))
      pending = transport.run('dsh-session-start', {
        hook_event_name: 'session_start', session_id: identity.session, cwd: identity.cwd,
      }).catch(error => {
        if (started.get(identity.session) === pending) started.delete(identity.session)
        throw error
      })
      started.set(identity.session, pending)
    }
    return pending
  }

  const waitForSession = (identity, signal) => {
    if (signal?.aborted) return Promise.reject(new Error('Reconc DSH session wait canceled'))
    if (sessionWaiters >= maxPendingCalls) return Promise.reject(new Error('Reconc DSH session wait capacity exceeded'))
    sessionWaiters++
    return new Promise((resolve, reject) => {
      const abort = () => {
        signal?.removeEventListener('abort', abort)
        reject(new Error('Reconc DSH session wait canceled'))
      }
      signal?.addEventListener('abort', abort, { once: true })
      startSession(identity).then(resolve, reject).finally(() => {
        signal?.removeEventListener('abort', abort)
        sessionWaiters--
      })
    })
  }

  const withinRouteDeadline = async (event, signal, work) => {
    const controller = new AbortController()
    const abort = () => controller.abort(signal.reason)
    const timer = setTimeout(() => controller.abort(new Error('Reconc hook timed out')), routeBudgets[event].timeoutMilliseconds)
    if (signal?.aborted) abort()
    else signal?.addEventListener('abort', abort, { once: true })
    try { return await work(controller.signal) }
    catch (error) { throw controller.signal.aborted ? controller.signal.reason : error }
    finally {
      clearTimeout(timer)
      signal?.removeEventListener('abort', abort)
    }
  }

  // required keeps the policy notice when optional runtime context is off;
  // hosts that predate the field ignore it.
  const context = ctx.systemPrompt.context({
    name: 'reconc-policy',
    order: 125,
    required: true,
    interpolate: false,
    text: 'This repository uses Reconc policy. Run `reconc agent-intro` for its compact command guide before making changes. Resolve policy findings and run the required Reconc CLI and repository checks before declaring completion.',
  })

  const preStep = ctx.on('agent/pre-step', async (step, next) => {
    const header = step.agent?.session?.header
    if (!disposing && header && isRepoDirectory(header.cwd) && typeof header.id === 'string' && header.id) {
      try { await withinRouteDeadline('dsh-session-start', step.signal, signal => waitForSession({ session: header.id, cwd: header.cwd }, signal)) }
      catch (error) { report('session', error?.message) }
    }
    return next()
  })

  // Relative file operations and new processes run in the session's current
  // directory, which the working_directory tool can move away from the
  // project directory recorded in the session header. The host service always
  // reports that directory; without it Reconc cannot place the call.
  const workingDirectory = agent => {
    try {
      const directory = ctx.get('workingDirectory')?.get(agent.session)
      return typeof directory === 'string' && isAbsolute(directory) ? directory : undefined
    } catch {
      return undefined
    }
  }

  // A session can select an execution host. Its tool calls then run on another
  // machine: they cannot touch this repository, and their results prove nothing
  // about it. Hosts without the selection have no such method.
  const remoteHost = agent => {
    const service = ctx.get('workingDirectory')
    return typeof service?.host === 'function' && service.host(agent.session) !== undefined
  }
  const remoteCalls = new WeakSet()

  const pre = ctx.on('tools/pre-execute', async (exec, next) => {
    // ToolRuntime also serves host callers outside an agent session.
    if (exec.agent === undefined) return next()
    const identity = executionIdentity(exec)
    if (identity && isRepoDirectory(identity.cwd) === false) return next()
    if (disposing) return { kind: 'deny', reason: 'Reconc extension is disposing' }
    if (identity) {
      let remote
      try { remote = remoteHost(identity.agent) }
      catch (error) { return { kind: 'deny', reason: text(error?.message, 'DeepSeek Harness could not report where this call runs') } }
      if (remote) {
        remoteCalls.add(exec)
        report('host', 'tool calls run on another machine; Reconc neither checks them nor counts them as evidence for this repository')
        return next()
      }
      const directory = workingDirectory(identity.agent)
      if (directory === undefined) {
        return { kind: 'deny', reason: 'DeepSeek Harness did not report this session\'s working directory, so Reconc cannot place its relative paths or new processes; use a DeepSeek Harness release with the workingDirectory service.' }
      }
      try {
        const output = await withinRouteDeadline('dsh-pre-tool-use', exec.signal, async signal => {
          await waitForSession(identity, signal)
          return transport.run('dsh-pre-tool-use', {
            hook_event_name: 'tools/pre-execute', session_id: identity.session, cwd: identity.cwd,
            working_directory: directory,
            tool_name: identity.name, tool_input: identity.arguments, tool_call_id: identity.call,
            root_call_id: identity.rootCall, agent_id: identity.agentId,
            bash_stateful: identity.name === 'bash' && statefulBash(),
          }, signal)
        })
        if (output) {
          const decision = JSON.parse(output)
          if (decision?.decision !== 'block' || typeof decision.reason !== 'string' || !decision.reason.trim()) {
            throw new Error('Invalid Reconc pre-tool decision')
          }
          return { kind: 'deny', reason: decision.reason.trim() }
        }
      } catch (error) {
        // A user cancellation is not a policy denial; hosts that predate the
        // cancel decision abort the call themselves once the signal fired.
        if (exec.signal?.aborted) return { kind: 'cancel' }
        return { kind: 'deny', reason: text(error?.message, 'Reconc policy evaluation failed') }
      }
    } else return { kind: 'deny', reason: 'Invalid Reconc tool execution identity' }
    return next()
  })

  const result = ctx.on('tools/result', (exec, outcome) => {
    const identity = executionIdentity(exec)
    if (!identity || !isRepoDirectory(identity.cwd) || disposing || remoteCalls.has(exec)) return
    if (observations.size >= maxPendingCalls) {
      if (!observationOverloadReported) {
        process.stderr.write('reconc dsh observation: pending result limit reached\n')
        observationOverloadReported = true
      }
      return
    }
    const event = outcome.isError ? 'dsh-post-tool-use-failure' : 'dsh-post-tool-use'
    const pending = transport.run(event, {
      hook_event_name: 'tools/result',
      session_id: identity.session,
      cwd: identity.cwd,
      tool_name: identity.name,
      tool_input: {},
      tool_call_id: identity.call,
      root_call_id: identity.rootCall,
      agent_id: identity.agentId,
      is_error: outcome.isError === true,
      error: typeof outcome.error?.message === 'string' ? outcome.error.message.slice(0, 2048) : undefined,
      result_observed: true,
    }).catch(error => {
      report('observation', error?.message)
    }).finally(() => observations.delete(pending))
    observations.add(pending)
  })

  const stop = ctx.on('agent/turn-stopping', async ({ agent, turn, signal }) => {
    const header = agent?.session?.header
    if (disposing || !header || !Object.isFrozen(header) || !isRepoDirectory(header.cwd) ||
        typeof header.id !== 'string' || !header.id || signal?.aborted) return
    try {
      const active = continued.has(agent) && continued.get(agent) === turn
      const output = await withinRouteDeadline('dsh-stop', signal, async stopSignal => {
        await waitForSession({ session: header.id, cwd: header.cwd }, stopSignal)
        return stopTransport.run('dsh-stop', {
          hook_event_name: 'agent/turn-stopping', session_id: header.id, cwd: header.cwd,
          agent_id: agent.id, stop_hook_active: active,
        }, stopSignal)
      })
      if (!output || signal?.aborted) return
      const decision = JSON.parse(output)
      const reason = decision?.decision === 'block' ? decision.reason :
        decision?.continue === true ? decision.additionalContext : undefined
      if (typeof reason !== 'string' || !reason.trim()) throw new Error('invalid Reconc DSH stop decision')
      if (active) return
      agent.steer({
        id: randomUUID(), role: 'user', content: [{ type: 'text', text: reason.trim() }],
        // Session format v4 rejects the retired shared `plugin` kind on reopen;
        // a producer-owned kind is valid on every supported host.
        source: { kind: 'reconc', form: 'notice', summary: 'Reconc requires another check' },
      })
      continued.set(agent, turn)
    } catch (error) {
      report('stop', error?.message)
    }
  })

  const disposed = ctx.on('agent/disposed', ({ agent }) => {
    const session = agent?.session?.header?.id
    if (typeof session === 'string') started.delete(session)
    continued.delete(agent)
  })

  const service = ctx.provide('reconcGuard', { repo })
  ctx.effect(() => async () => {
    disposing = true
    diagnostics.close()
    service()
    result()
    stop()
    disposed()
    pre()
    preStep()
    context()
    await Promise.all([transport.close(), stopTransport.close()])
    await Promise.allSettled(observations)
    started.clear()
  }, 'reconc.dsh.worker')
}
