"use strict";
// The body of a function that returns the recorder of entries. It runs before
// every Node program of the marked run, because a test can replace the functions
// of fs, and again in a changed module that finds no recorder. PLACE is the
// marker file, LOST the text for an entry that could not be written.
const own = typeof process === "object" && process ? process : undefined;
if (own && own.__reconcMark) return own.__reconcMark;

const load = (name) => {
  if (own.getBuiltinModule) return own.getBuiltinModule(name);
  return typeof require === "function" ? require(name) : own.mainModule.require(name);
};

// original returns a function only if nobody replaced it yet. A mock can take
// over the name, but it carries properties of its own.
const original = (owner, name) => {
  const found = owner[name];
  const plain = Object.getOwnPropertyNames(found).every((one) => ["length", "name", "prototype"].includes(one));
  return plain && Function.prototype.toString.call(found).startsWith(`function ${name}(`) ? found : undefined;
};

let write;
let spawn;
try {
  spawn = original(load("node:child_process"), "spawnSync");
  const files = load("node:fs");
  const open = original(files, "openSync");
  const put = original(files, "writeSync");
  if (open && put) {
    // The open file stays real when a test puts another file system in place.
    const file = open(PLACE, "a");
    write = (text) => put(file, text) === text.length;
  }
} catch {
  // save goes the other ways.
}

const save = (mark) => {
  const text = JSON.stringify(mark).replace(/[^\x20-\x7e]/g, (one) => "\\u" + one.charCodeAt(0).toString(16).padStart(4, "0")) + "\n";
  try {
    if (write(text)) return;
  } catch {
    // A program of its own does not see what the test replaced.
  }
  try {
    const code = "require('node:fs').appendFileSync(process.argv[1], process.argv[2])";
    if (spawn(own.execPath, ["-e", code, PLACE, text], { env: {}, stdio: "ignore" }).status === 0) return;
  } catch {
    // Then at least the output says it.
  }
  if (own && own._rawDebug) own._rawDebug(LOST);
  else console.error(LOST);
};

// holdsConcurrent says for each file of Jest whether its tests can overlap.
const holdsConcurrent = new WeakMap();
const overlaps = (block) => {
  if (!holdsConcurrent.has(block)) {
    holdsConcurrent.set(block, block.children.some((one) => (one.type === "test" ? one.concurrent : overlaps(one))));
  }
  return holdsConcurrent.get(block);
};

// running names the test that runs now. Both runners also keep a name for expect,
// but it stays there during the hooks after a test. all is the file whose tests
// share what no single test did, or "" if the files share their modules.
const running = (scope) => {
  const state = (scope[Symbol.for("$$jest-matchers-object")] || {}).state || {};
  const names = [];
  const worker = scope.__vitest_worker__;
  if (worker) {
    const task = worker.current || {};
    const file = (task.file || task).filepath || worker.filepath || state.testPath || "";
    const config = worker.config || {};
    const isolated = config.isolate === true && !Object.values(config.poolOptions || {}).some((one) => one && one.isolate === false);
    // The pools with a virtual machine give every file modules of its own.
    const apart = isolated || String((task.file || task).pool).startsWith("vm");
    const all = apart ? file : "";
    // A test that skips itself stays the current one.
    if (!task.type || task.type === "suite" || task.mode === "skip" || task.mode === "todo") return { file, all, test: "" };
    for (let one = task; one; one = one.suite) {
      if (one.concurrent) return { file, all, test: "" };
      if (one.name) names.unshift(one.name);
    }
    return { file, all, test: names.join(" ") };
  }
  const file = state.testPath || "";
  const key = Object.getOwnPropertySymbols(scope).find((one) => one.description === "JEST_STATE_SYMBOL");
  const circus = key && scope[key];
  const test = circus && circus.currentlyRunningTest;
  if (!test || overlaps(circus.rootDescribeBlock)) return { file, all: file, test: "" };
  for (let one = test; one.parent; one = one.parent) names.unshift(one.name);
  return { file, all: file, test: names.join(" ") };
};

const loading = /node:internal\/(?:modules|vm)|\/jest-runtime\/|module-evaluator|module-runner|\/vite-node\//;
const runner = /\/node_modules\/(?:jest-circus|jest-each|@vitest\/runner)\/|\/vitest\/dist\/chunks\/run\./;

// stackOf reads the stack of the caller, with the given way to print it.
const stackOf = (scope, print) => {
  const known = scope.Error;
  const before = ["stackTraceLimit", "prepareStackTrace"].map((name) => [name, Object.getOwnPropertyDescriptor(known, name)]);
  try {
    known.stackTraceLimit = 200;
    if (print) known.prepareStackTrace = print;
    return new known().stack;
  } finally {
    for (const [name, descriptor] of before) {
      if (descriptor) Object.defineProperty(known, name, descriptor);
      else delete known[name];
    }
  }
};

const noted = new Set();
const places = new Map();
const counts = new Map();
const maxStacks = 2000;
const maxPlaces = 500;
let busy = false;

const note = (label, file, test, stack) => {
  const key = JSON.stringify([label, file, test, stack]);
  if (noted.has(key)) return;
  noted.add(key);
  save({ label, file, test, stack });
};

// origin tells whether the running test caused this entry. Its result can also
// serve every test of the file: a module loads only once, and so does a fixture
// of the file. Work that a hook left behind goes on during the tests, and only
// the places in the project can show where it began.
const origin = (scope, label, all) => {
  const unclear = () => note(label, all, "", "");
  if (noted.has(JSON.stringify([label, all, "", ""]))) return;
  const key = label + "\0" + all;
  const count = (counts.get(key) || 0) + 1;
  counts.set(key, count);
  if (count > maxStacks) return void unclear();
  const frames = stackOf(scope, (_, sites) => sites.map((one) => [one.getFunctionName() || "", String(one.getFileName() || "").replace(/\\/g, "/"), one.getLineNumber(), one.getColumnNumber()].join(" ")));
  if (!Array.isArray(frames)) return void unclear();
  const text = frames.join("\n");
  const fixture = /resolve\w*Fixture/.test(text) && !text.includes("resolveTestFixtureValue");
  if (fixture || text.includes("resolveScopeFixtureValue") || loading.test(text)) return void unclear();
  const seen = places.get(key) || new Set();
  if (runner.test(text) || seen.has(text)) return;
  places.set(key, seen.add(text));
  if (seen.size > maxPlaces) return void unclear();
  const stack = String(stackOf(scope)).split("\n").filter((line) => /:\d+:\d+\)?$/.test(line) && !/node:|node_modules/.test(line));
  note(label, all, "", stack.join("\n"));
};

const mark = (scope, label) => {
  if (busy) return;
  busy = true;
  try {
    const { file, all, test } = running(scope);
    if (test) {
      note(label, file, test, "");
      origin(scope, label, all);
    } else note(label, all, "", "");
  } catch {
    note(label, "", "", "");
  } finally {
    busy = false;
  }
};
if (own) Object.defineProperty(own, "__reconcMark", { value: mark, configurable: true });
return mark;
