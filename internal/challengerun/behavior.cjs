"use strict";
// Gives changed TypeScript and JavaScript files their old behavior behind the
// new names. Usage: node behavior.cjs QUESTION ANSWER. Both are JSON; see
// helperFile and helperAnswer in behavior.go. The parser is the typescript
// package that the project installed, found from RECONC_RESOLVE_FROM.
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");

// ts is the parser: the guards, kinds and parse of the package. Version 7 has
// another interface than the versions before it.
let ts;

const loadParser = (from) => {
  const load = createRequire(path.join(from, "resolve.js"));
  const classic = load("typescript");
  if (typeof classic.createSourceFile === "function") {
    return {
      ...classic,
      parse: (name, text) => {
        const tree = classic.createSourceFile(name, text, classic.ScriptTarget.Latest, true, kindOf(name));
        if (tree.parseDiagnostics && tree.parseDiagnostics.length > 0) throw new SyntaxError(name);
        return tree;
      },
      close: () => {},
    };
  }
  const { API } = load("typescript/sync");
  const guards = load("typescript/ast");
  const api = new API();
  const kinds = guards.SyntaxKind;
  return {
    ...guards,
    isTypeAssertionExpression: (node) => node.kind === kinds.TypeAssertionExpression,
    isGetAccessor: guards.isGetAccessorDeclaration,
    isSetAccessor: guards.isSetAccessorDeclaration,
    isStringLiteralLike: (node) => node.kind === kinds.StringLiteral || node.kind === kinds.NoSubstitutionTemplateLiteral,
    isClassLike: (node) => guards.isClassDeclaration(node) || guards.isClassExpression(node),
    parse: (name, text) => api.createSourceFile(name, text, { scriptKind: kindOf(name) }).sourceFile,
    close: () => api.close(),
  };
};

const children = (node) => {
  const found = [];
  if (typeof node.forEachChild === "function") node.forEachChild((one) => void found.push(one));
  else ts.forEachChild(node, (one) => void found.push(one));
  return found;
};

const modifiers = (node) => [...(node.modifiers || [])];

const kindOf = (name) => {
  const extension = path.extname(name);
  if (extension === ".tsx") return ts.ScriptKind.TSX;
  if (extension === ".jsx") return ts.ScriptKind.JSX;
  return /ts$/.test(extension) ? ts.ScriptKind.TS : ts.ScriptKind.JSX;
};
const isTyped = (name) => /\.[cm]?tsx?$/.test(name);

const isFunction = (node) => node && (ts.isArrowFunction(node) || ts.isFunctionExpression(node) || ts.isFunctionDeclaration(node) ||
  ts.isMethodDeclaration(node) || ts.isGetAccessor(node) || ts.isSetAccessor(node) || ts.isConstructorDeclaration(node));

// unwrap removes what TypeScript puts around a value.
const unwrap = (node) => {
  while (node && (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isTypeAssertionExpression(node) ||
    ts.isNonNullExpression(node) || (ts.isSatisfiesExpression && ts.isSatisfiesExpression(node)))) node = node.expression;
  return node;
};

const nameText = (name) => (name && (ts.isIdentifier(name) || ts.isPrivateIdentifier(name) || ts.isStringLiteralLike(name) || ts.isNumericLiteral(name)) ? name.text : undefined);

class Module {
  constructor(name, text) {
    this.path = name;
    this.text = text;
    this.tree = ts.parse(name, text);
    this.functions = [];
    this.classes = new Map();
    this.names = new Map();
    this.inert = [];
    for (const statement of this.tree.statements) this.statement(statement, "");
  }

  add(key, node, owner, holder) {
    let unique = key;
    for (let count = 2; this.functions.some((one) => one.key === unique); count++) unique = `${key}#${count}`;
    this.functions.push({ module: this, key: unique, node, owner, holder: holder || node });
  }

  declare(name, node) {
    if (name && !this.names.has(name)) this.names.set(name, node);
  }

  statement(node, prefix) {
    if (ts.isImportDeclaration(node) || ts.isImportEqualsDeclaration(node)) {
      this.inert.push(this.lines(node));
      for (const name of importedNames(node)) this.declare(name, node);
    } else if (ts.isInterfaceDeclaration(node) || ts.isTypeAliasDeclaration(node)) {
      // Types leave no trace in the running program.
      this.inert.push(this.lines(node));
      this.declare(nameText(node.name), node);
    } else if (ts.isFunctionDeclaration(node)) {
      const name = nameText(node.name) || "default";
      if (!prefix) this.declare(name, node);
      if (node.body) this.add(prefix + name, node);
      else this.inert.push(this.lines(node));
    } else if (ts.isClassDeclaration(node)) {
      const name = nameText(node.name) || "default";
      if (!prefix) this.declare(name, node);
      this.members(node, prefix + name);
    } else if (ts.isVariableStatement(node)) {
      for (const one of node.declarationList.declarations) {
        for (const name of boundNames(one.name)) if (!prefix) this.declare(name, node);
        const name = nameText(one.name);
        if (name) this.value(one.initializer, prefix + name, node);
      }
    } else if (ts.isExportAssignment(node)) {
      this.declare("default", node);
      this.value(node.expression, prefix + "default", node);
    } else if (ts.isExportDeclaration(node)) {
      this.inert.push(this.lines(node));
    } else if (ts.isEnumDeclaration(node)) {
      if (!prefix) this.declare(nameText(node.name), node);
    } else if (ts.isModuleDeclaration(node) && node.body && ts.isModuleBlock(node.body)) {
      if (!prefix) this.declare(nameText(node.name), node);
      for (const inner of node.body.statements) this.statement(inner, `${prefix}${nameText(node.name)}.`);
    } else if (ts.isExpressionStatement(node) && ts.isBinaryExpression(node.expression) && node.expression.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
      // module.exports = ..., exports.name = ... and Type.prototype.name = ...
      this.value(node.expression.right, prefix + node.expression.left.getText(this.tree), node);
    }
  }

  value(node, key, holder) {
    node = unwrap(node);
    if (!node) return;
    if (ts.isArrowFunction(node) || ts.isFunctionExpression(node)) this.add(key, node, undefined, holder);
    else if (ts.isClassExpression(node)) this.members(node, key);
    else if (ts.isObjectLiteralExpression(node)) {
      for (const property of node.properties) {
        const name = nameText(property.name);
        if (!name) continue;
        if (isFunction(property)) this.add(accessorKey(property, `${key}.${name}`), property);
        else if (ts.isPropertyAssignment(property)) this.value(property.initializer, `${key}.${name}`, property);
      }
    }
  }

  members(node, key) {
    this.classes.set(key, node);
    for (const member of node.members) {
      const name = ts.isConstructorDeclaration(member) ? "constructor" : nameText(member.name);
      if (!name) continue;
      if (isFunction(member)) {
        if (member.body) this.add(accessorKey(member, `${key}.${name}`), member, key);
        else this.inert.push(this.lines(member));
      } else if (ts.isPropertyDeclaration(member) && member.initializer) this.value(member.initializer, `${key}.${name}`, member);
    }
  }

  lines(node) {
    const line = (at) => this.tree.getLineAndCharacterOfPosition(at).line + 1;
    return [line(node.getStart(this.tree)), line(node.getEnd())];
  }

  source(node) {
    return node.getText(this.tree);
  }
}

const accessorKey = (node, key) => (ts.isGetAccessor(node) ? `get ${key}` : ts.isSetAccessor(node) ? `set ${key}` : key);

const boundNames = (name) => {
  if (ts.isIdentifier(name)) return [name.text];
  return name.elements.flatMap((one) => (one.name ? boundNames(one.name) : []));
};

const importedNames = (node) => {
  if (ts.isImportEqualsDeclaration(node)) return [node.name.text];
  const clause = node.importClause;
  if (!clause) return [];
  const names = clause.name ? [clause.name.text] : [];
  const bindings = clause.namedBindings;
  if (bindings && ts.isNamespaceImport(bindings)) names.push(bindings.name.text);
  else if (bindings) names.push(...bindings.elements.map((one) => one.name.text));
  return names;
};

// plain describes a node without comments and layout, to compare two versions.
const plain = (node, module) => {
  if (!node) return "";
  const inner = children(node);
  const text = inner.length > 0 ? inner.map((one) => plain(one, module)).join(",") : module.source(node);
  const empty = inner.length === 0 && /^[[({]/.test(text);
  return `${node.kind}${node.operator || ""}${node.keywordToken || ""}${node.isTypeOnly ? "t" : ""}${ts.isVariableDeclarationList(node) ? node.flags & 7 : ""}(${empty ? "" : text})`;
};

const usedNames = (nodes) => {
  const names = new Set();
  const visit = (node) => {
    if (ts.isIdentifier(node)) names.add(node.text);
    children(node).forEach(visit);
  };
  nodes.forEach(visit);
  return names;
};

const mentions = (node, kind) => children(node).some((one) => one.kind === kind ||
  !ts.isClassLike(one) && !ts.isFunctionDeclaration(one) && !ts.isFunctionExpression(one) && mentions(one, kind));

const parametersText = (node, module) => (node.parameters.length === 0 ? "" : module.text.slice(node.parameters[0].getStart(module.tree), node.parameters[node.parameters.length - 1].getEnd()));

// bodyText is the content of a body in braces.
const bodyText = (node, module) => {
  if (ts.isBlock(node.body)) return module.text.slice(node.body.getStart(module.tree) + 1, node.body.getEnd() - 1);
  return ` return (${module.source(node.body)}); `;
};

// headOf holds what a head does besides naming: modifiers, decorators, default
// values. It stays new, so a head that differs does not go back with the body.
const headOf = (node, module) => [...modifiers(node).map((one) => module.source(one)), node.asteriskToken ? "*" : "",
  ...node.parameters.map((one) => plain(one.initializer, module))].filter(Boolean).join();

// linesBack are the lines of a function that go back with its body.
const linesBack = (one, other) => {
  if (headOf(one.node, one.module) === headOf(other.node, other.module)) return one.module.lines(one.holder);
  // The body begins on the last line of the head.
  return [one.module.lines(one.node.body)[0] + 1, one.module.lines(one.holder)[1]];
};

const isTrivial = (node) => ts.isBlock(node.body) && node.body.statements.length === 0;

// restored is the body that runs the old function behind the new signature.
const restored = (origin, node, module) => {
  const old = origin.node;
  const text = bodyText(old, origin.module);
  const names = (one, from) => one.parameters.map((parameter) => `${parameter.dotDotDotToken ? "..." : ""}${plain(parameter.name, from)}=${plain(parameter.initializer, from)}`).join();
  if (ts.isConstructorDeclaration(node)) return restoredConstructor(origin, node, module, text);
  if (names(old, origin.module) === names(node, module)) return text;
  const inputs = parametersText(old, origin.module);
  const isAsync = modifiers(old).some((one) => one.kind === ts.SyntaxKind.AsyncKeyword);
  if (mentions(old.body, ts.SyntaxKind.SuperKeyword)) return undefined;
  if (ts.isArrowFunction(node) || ts.isArrowFunction(old)) {
    if (!node.parameters.every((parameter) => ts.isIdentifier(parameter.name))) return undefined;
    const given = node.parameters.map((parameter) => `${parameter.dotDotDotToken ? "..." : ""}${parameter.name.text}`).join(", ");
    if (!ts.isArrowFunction(old)) return undefined;
    return ` return (${isAsync ? "async " : ""}(${inputs}) => {${text}})(${given}); `;
  }
  const call = `(${isAsync ? "async " : ""}function${old.asteriskToken ? "*" : ""} (${inputs}) {${text}}).apply(this, arguments)`;
  return node.asteriskToken ? ` return yield* ${call}; ` : ` return ${call}; `;
};

// restoredConstructor gives an old constructor its parameters by position.
// "constructor(private items)" also sets a property.
const restoredConstructor = (origin, node, module, text) => {
  const old = origin.node;
  let head = "";
  for (const [index, parameter] of old.parameters.entries()) {
    const now = node.parameters[index];
    const isProperty = modifiers(parameter).length > 0;
    if (!ts.isIdentifier(parameter.name)) {
      if (now && module.source(now.name) === origin.module.source(parameter.name)) continue;
      return undefined;
    }
    const name = parameter.name.text;
    const present = node.parameters.some((one) => ts.isIdentifier(one.name) && one.name.text === name);
    if (!present) {
      if (now && !ts.isIdentifier(now.name)) return undefined;
      const given = now ? now.name.text : "undefined";
      const fallback = parameter.initializer && origin.module.source(parameter.initializer);
      head += ` const ${name} = ${fallback ? `${given} === undefined ? (${fallback}) : ` : ""}${given};`;
    }
    if (isProperty) head += ` this.${name} = ${name};`;
  }
  if (!head) return text;
  // Nothing may touch "this" before the parent class is ready.
  const parent = old.body.statements.findIndex((one) => ts.isExpressionStatement(one) && ts.isCallExpression(one.expression) && one.expression.expression.kind === ts.SyntaxKind.SuperKeyword);
  if (parent < 0) return head + text;
  const at = old.body.statements[parent].getEnd() - old.body.getStart(origin.module.tree) - 1;
  return `${text.slice(0, at)};${head}${text.slice(at)}`;
};

class Edits {
  constructor(module) {
    this.module = module;
    this.list = [];
    this.imports = new Map();
    this.appended = new Map();
  }

  body(node, text) {
    this.list.push({ from: node.body.getStart(this.module.tree), to: node.body.getEnd(), text: `{${text}}` });
  }

  member(node, text) {
    this.list.push({ from: node.getEnd() - 1, to: node.getEnd() - 1, text: `\n${text}\n` });
  }

  append(node, text) {
    const target = ts.isImportDeclaration(node) || ts.isImportEqualsDeclaration(node) ? this.imports : this.appended;
    target.set(text, node.pos);
  }

  get used() {
    return this.list.length + this.imports.size + this.appended.size > 0;
  }

  apply() {
    let text = this.module.text;
    for (const edit of this.list.sort((a, b) => b.from - a.from || b.to - a.to)) text = text.slice(0, edit.from) + edit.text + text.slice(edit.to);
    const inOrder = (entries) => [...entries].sort((a, b) => a[1] - b[1]).map((one) => one[0]);
    const tail = inOrder(this.appended);
    if (tail.length > 0) text += `\n${tail.join("\n")}\n`;
    const shebang = /^#!.*\n/.exec(text);
    const start = shebang ? shebang[0].length : 0;
    // Old bodies need not fit the new types.
    const head = [isTyped(this.module.path) ? "// @ts-nocheck" : "", ...inOrder(this.imports)].filter(Boolean);
    const directives = /^(?:\s|\/\/.*\n|\/\*[\s\S]*?\*\/)*(?:(['"])use [^'"\n]*\1;?\s*)*/.exec(text.slice(start))[0].length;
    if (this.imports.size === 0) return text.slice(0, start) + head.map((line) => `${line}\n`).join("") + text.slice(start);
    return text.slice(0, start) + (isTyped(this.module.path) ? "// @ts-nocheck\n" : "") + text.slice(start, start + directives) +
      inOrder(this.imports).join("\n") + "\n" + text.slice(start + directives);
  }
}

// supply adds what old bodies use from their old module and the new one lacks.
const supply = (edits, origin, nodes, added) => {
  const waiting = [...usedNames(nodes)];
  while (waiting.length > 0) {
    const name = waiting.shift();
    const node = origin.names.get(name);
    if (!node || edits.module.names.has(name) || added.has(name)) continue;
    added.add(name);
    if (ts.isImportDeclaration(node)) edits.append(node, importOf(node, name, origin));
    else {
      edits.append(node, origin.source(node));
      waiting.push(...usedNames([node]));
    }
  }
};

const importOf = (node, name, module) => {
  const from = module.source(node.moduleSpecifier);
  const clause = node.importClause;
  if (clause.name && clause.name.text === name) return `import ${name} from ${from};`;
  if (ts.isNamespaceImport(clause.namedBindings)) return `import * as ${name} from ${from};`;
  const one = clause.namedBindings.elements.find((element) => element.name.text === name);
  return `import ${clause.isTypeOnly ? "type " : ""}{ ${module.source(one)} } from ${from};`;
};

const reshape = (files) => {
  const answer = { files: {}, restored: [], emptied: [], names: false, covered: {}, old_covered: {}, inert: {}, old_inert: {}, tests: {} };
  const old = new Map(files.filter((one) => one.old !== null).map((one) => [one.path, new Module(one.path, one.old)]));
  const fresh = new Map(files.filter((one) => one.new !== null).map((one) => [one.path, new Module(one.path, one.new)]));
  const find = (module, key) => module && module.functions.find((one) => one.key === key);
  for (const module of fresh.values()) answer.inert[module.path] = module.inert;
  for (const module of old.values()) {
    answer.old_inert[module.path] = module.inert;
    answer.old_covered[module.path] = [];
  }
  const originOf = (one) => {
    const here = find(old.get(one.module.path), one.key);
    if (here) return here;
    const lost = [...old.values()].filter((module) => module.path !== one.module.path && !find(fresh.get(module.path), one.key)).map((module) => find(module, one.key)).filter(Boolean);
    return lost.length === 1 ? lost[0] : undefined;
  };
  for (const module of fresh.values()) {
    const edits = new Edits(module);
    const added = new Set();
    const needs = [];
    const covered = (answer.covered[module.path] = []);
    for (const one of module.functions) {
      const origin = originOf(one);
      const { node } = one;
      if (!origin) {
        // Without its constructor an object has no properties at all.
        if (ts.isConstructorDeclaration(node) && !isTrivial(node)) continue;
        covered.push(module.lines(one.holder));
        answer.names = true;
        if (isTrivial(node)) continue;
        answer.emptied.push([module.path, one.key]);
        edits.body(node, "");
        continue;
      }
      covered.push(linesBack(one, origin));
      answer.old_covered[origin.module.path].push(linesBack(origin, one));
      const same = parametersText(origin.node, origin.module) === parametersText(node, module);
      answer.names = answer.names || !same;
      if (plain(origin.node.body, origin.module) === plain(node.body, module)) continue;
      const text = restored(origin, node, module);
      if (text === undefined) {
        const parameters = module.source(node).slice(0, node.body.getStart(module.tree) - node.getStart(module.tree));
        if (node.parameters.length === 0 || !parameters) {
          answer.emptied.push([module.path, one.key]);
          edits.body(node, "");
          continue;
        }
        // The old parameters stand for the new ones; the old callers fit them.
        edits.list.push({ from: node.parameters[0].getStart(module.tree), to: node.parameters[node.parameters.length - 1].getEnd(), text: parametersText(origin.node, origin.module) });
        edits.body(node, bodyText(origin.node, origin.module));
      } else edits.body(node, text);
      answer.restored.push([module.path, one.key]);
      needs.push([origin.module, [origin.node]]);
    }
    const before = old.get(module.path);
    if (before) {
      // Old bodies and old tests can use what the change removed.
      for (const one of before.functions) {
        if (!one.owner || find(module, one.key) || !module.classes.has(one.owner) || one.key.includes("#")) continue;
        edits.member(module.classes.get(one.owner), before.source(one.node));
        answer.restored.push([module.path, one.key]);
        answer.old_covered[before.path].push(before.lines(one.node));
        needs.push([before, [one.node]]);
      }
      for (const [name, node] of before.names) {
        if (module.names.has(name) || added.has(name) || ts.isImportDeclaration(node) || ts.isImportEqualsDeclaration(node)) continue;
        added.add(name);
        const clash = [...before.names].some(([other, holder]) => holder === node && module.names.has(other));
        if (clash) continue;
        edits.append(node, before.source(node));
        if (find(before, name)) answer.restored.push([module.path, name]);
        answer.old_covered[before.path].push(before.lines(node));
        needs.push([before, [node]]);
      }
    }
    for (const [origin, nodes] of needs) supply(edits, origin, nodes, added);
    if (!edits.used) continue;
    const text = edits.apply();
    new Module(module.path, text);
    answer.files[module.path] = text;
  }
  for (const module of old.values()) {
    if (fresh.has(module.path)) continue;
    // A removed module comes back whole.
    answer.files[module.path] = module.text;
    answer.old_covered[module.path].push([1, module.tree.getLineAndCharacterOfPosition(module.text.length).line + 1]);
    answer.restored.push(...module.functions.map((one) => [module.path, one.key]));
  }
  return answer;
};

const isTestFile = (name) => /(^|\/)(__tests__|tests?|spec)\//.test(name) || /[._-](test|spec)\.[cm]?[jt]sx?$/.test(name) || /(^|\/)test\.[cm]?[jt]sx?$/.test(name);

// spliced replaces parts of a text, given as [from, to, text].
const spliced = (text, parts) => {
  for (const [from, to, piece] of [...parts].sort((a, b) => b[0] - a[0])) text = text.slice(0, from) + piece + text.slice(to);
  return text;
};

// rest lists what a module does outside of its functions, one text per statement.
const rest = (module) => module.tree.statements.map((statement) => {
  const from = statement.getStart(module.tree);
  const parts = module.functions.map((one) => [one, one.node.getStart(module.tree), one.node.getEnd()])
    .filter(([, start, end]) => start >= from && end <= statement.getEnd()).map(([one, start, end]) => [start - from, end - from, one.key]);
  return { line: module.lines(statement)[0], text: spliced(module.source(statement), parts) };
});

const testCall = (node) => {
  let callee = node.expression;
  while (callee && !ts.isIdentifier(callee)) callee = callee.expression || callee.tag;
  if (!callee || !["test", "it", "describe", "suite", "fit", "xit", "fdescribe", "xdescribe"].includes(callee.text)) return undefined;
  const title = node.arguments[0];
  return title && ts.isStringLiteralLike(title) ? { group: /describe|suite/.test(callee.text), title: title.text } : undefined;
};

// testTexts holds the source of every test by its full name, and under "*"
// what is left of the file without them.
const testTexts = (module) => {
  const found = new Map();
  const parts = [];
  const visit = (node, names) => {
    const call = ts.isCallExpression(node) ? testCall(node) : undefined;
    if (call && !call.group) {
      found.set([...names, call.title].join(" > "), module.source(node));
      parts.push([node.getStart(module.tree), node.getEnd(), ""]);
      return;
    }
    for (const child of children(node)) visit(child, call ? [...names, call.title] : names);
  };
  visit(module.tree, []);
  found.set("*", spliced(module.text, parts).replace(/[\s;]+/g, " "));
  return found;
};

// wholeFiles holds what the modules contain that only one version of the project has:
// functions, and the statements around them by directory. A renamed file keeps both,
// and another directory only leaves the functions as they are.
const wholeFiles = (modules, present, missing) => {
  const found = { functions: new Set(), statements: new Set() };
  for (const { path: name, [present]: module, [missing]: other } of modules) {
    if (!module || other) continue;
    for (const one of module.functions) found.functions.add(one.key + "\0" + module.source(one.node));
    for (const one of rest(module)) found.statements.add(path.dirname(name) + "\0" + one.text);
  }
  return found;
};

// enter writes a mark at the start of every changed function and lets it go on.
const enter = (files) => {
  const answer = { files: {}, restored: [], emptied: [], unmeasured: [], tests: {} };
  const parse = (name, text) => (text === null || text === undefined ? undefined : new Module(name, text));
  const modules = files.map((one) => ({ path: one.path, old: parse(one.path, one.old), fresh: parse(one.path, one.new) }));
  const left = wholeFiles(modules, "old", "fresh");
  const arrived = wholeFiles(modules, "fresh", "old");
  for (const { path: name, old, fresh } of modules) {
    if (isTestFile(name)) {
      const before = old ? testTexts(old) : new Map();
      const now = fresh ? testTexts(fresh) : new Map();
      answer.tests[name] = [...now].filter(([title, text]) => before.get(title) !== text).map(([title]) => title);
      continue;
    }
    const previous = new Map(old ? old.functions.map((one) => [one.key, old.source(one.node)]) : []);
    const parameters = new Map(old ? old.functions.map((one) => [one.key, parametersText(one.node, old)]) : []);
    const parts = [];
    for (const one of fresh ? fresh.functions : []) {
      const text = fresh.source(one.node);
      const known = previous.get(one.key);
      previous.delete(one.key);
      if (known === text || (!old && left.functions.has(one.key + "\0" + text)) || !one.node.body) continue;
      const label = `${one.key} ${name}:${fresh.lines(one.node)[0]}`;
      // A default value or a pattern can fail before the first statement.
      const early = one.node.parameters.some((parameter) => parameter.initializer || !ts.isIdentifier(parameter.name));
      if (early && known !== undefined && parameters.get(one.key) !== parametersText(one.node, fresh)) {
        answer.unmeasured.push(`${name}:${fresh.lines(one.node)[0]} parameters of ${one.key}`);
      }
      // The end of the file holds this function; see scriptRecorder.
      const mark = `__reconcEnter(${JSON.stringify(label)})`;
      const body = one.node.body;
      if (ts.isBlock(body)) {
        let at = body.getStart(fresh.tree) + 1;
        for (const statement of body.statements) {
          if (!ts.isExpressionStatement(statement) || !ts.isStringLiteralLike(statement.expression)) break;
          at = statement.getEnd();
        }
        parts.push([at, at, `;${mark};`]);
      } else {
        parts.push([body.getStart(fresh.tree), body.getStart(fresh.tree), `(${mark},(`], [body.getEnd(), body.getEnd(), "))"]);
      }
      answer.restored.push([name, one.key]);
    }
    for (const [key, text] of previous) if (fresh || !arrived.functions.has(key + "\0" + text)) answer.emptied.push([name, key]);
    const outside = new Set(old ? rest(old).map((one) => one.text) : []);
    for (const one of fresh ? rest(fresh) : []) {
      if (!outside.has(one.text) && (old || !left.statements.has(path.dirname(name) + "\0" + one.text))) answer.unmeasured.push(`${name}:${one.line} ${one.text.split("\n")[0].slice(0, 60)}`);
    }
    if (parts.length > 0) answer.files[name] = spliced(fresh.text, parts);
  }
  return answer;
};

const main = () => {
  const [, , question, output] = process.argv;
  let answer;
  try {
    ts = loadParser(process.env.RECONC_RESOLVE_FROM);
    const files = JSON.parse(fs.readFileSync(question, "utf8"));
    answer = process.env.RECONC_ENTRY_MARKS ? enter(files) : reshape(files);
  } catch (problem) {
    answer = { error: String(problem) };
  }
  if (ts) ts.close();
  fs.writeFileSync(output, JSON.stringify(answer));
};

main();
