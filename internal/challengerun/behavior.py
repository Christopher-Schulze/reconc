"""Give changed Python files their old behavior behind the new names.

Usage: behavior.py QUESTION ANSWER. Both are JSON; see helperFile and
helperAnswer in behavior.go. The program reads and writes nothing else.
"""
import ast
import json
import sys
import textwrap

CONSTRUCTORS = {"__init__", "__new__", "__post_init__", "__init_subclass__", "__set_name__", "__class_getitem__"}
FUNCTIONS = (ast.FunctionDef, ast.AsyncFunctionDef)
SCOPES = FUNCTIONS + (ast.Lambda, ast.ClassDef)


class Function:
    def __init__(self, module, node, key, owner):
        self.module, self.node, self.key, self.owner = module, node, key, owner

    def lines(self):
        first = min([self.node.lineno] + [one.lineno for one in self.node.decorator_list])
        return [first, self.node.end_lineno]

    def covered(self, other):
        """The lines that go back with the body. Decorators, default values and
        async stay new, so a head that differs in them does not count."""
        if other is None or head(self.node) == head(other.node):
            return self.lines()
        return [max(self.node.body[0].lineno, self.node.lineno + 1), self.node.end_lineno]


class Module:
    def __init__(self, path, text):
        self.path, self.text = path, text
        self.tree = ast.parse(text)
        # Columns of the parser count bytes, and lines end only at line feeds.
        self.raw = text.encode("utf-8").replace(b"\r\n", b"\n").replace(b"\r", b"\n").split(b"\n")
        self.functions, self.classes, self.names, self.inert = [], {}, {}, []
        self.collect(self.tree.body, "", None)

    def collect(self, body, prefix, owner):
        for node in body:
            if isinstance(node, FUNCTIONS):
                key, count = prefix + node.name, 1
                while any(one.key == key for one in self.functions):
                    count += 1
                    key = "%s%s#%d" % (prefix, node.name, count)
                self.functions.append(Function(self, node, key, owner))
                if owner is None:
                    self.names.setdefault(node.name, node)
            elif isinstance(node, ast.ClassDef):
                self.classes.setdefault(prefix + node.name, node)
                if owner is None:
                    self.names.setdefault(node.name, node)
                self.collect(node.body, prefix + node.name + ".", node)
            elif isinstance(node, (ast.Import, ast.ImportFrom)):
                self.inert.append([node.lineno, node.end_lineno])
                if owner is None:
                    for one in node.names:
                        self.names.setdefault((one.asname or one.name).split(".")[0], node)
            elif isinstance(node, (ast.Assign, ast.AnnAssign, ast.AugAssign)) and owner is None:
                for target in node.targets if isinstance(node, ast.Assign) else [node.target]:
                    for one in ast.walk(target):
                        if isinstance(one, ast.Name):
                            self.names.setdefault(one.id, node)
            else:
                for field in ("body", "orelse", "finalbody"):
                    inner = getattr(node, field, None)
                    if isinstance(inner, list):
                        self.collect(inner, prefix, owner)
                for handler in getattr(node, "handlers", []):
                    self.collect(handler.body, prefix, owner)

    def source(self, node):
        """The text of a node with its decorators, without its indentation."""
        first = min([node.lineno] + [one.lineno for one in getattr(node, "decorator_list", [])])
        alone = not self.raw[first - 1][: node.col_offset].strip() and not self.raw[node.end_lineno - 1][node.end_col_offset :].strip(b" \t;")
        if alone and not spans_lines(node):
            return textwrap.dedent(b"\n".join(self.raw[first - 1 : node.end_lineno]).decode("utf-8"))
        return ast.unparse(node)


def spans_lines(node):
    """Whether a string goes over several lines, so indenting would change it."""
    for one in ast.walk(node):
        if isinstance(one, (ast.Constant, ast.JoinedStr)) and one.end_lineno != one.lineno:
            return True
    return False


def documented(body):
    first = body[0] if body else None
    return isinstance(first, ast.Expr) and isinstance(first.value, ast.Constant) and isinstance(first.value.value, str)


def meaning(node):
    """The body without its documentation, to compare two versions."""
    body = node.body[1:] if documented(node.body) else node.body
    return [ast.dump(one) for one in body]


def head(node):
    values = node.args.defaults + [one for one in node.args.kw_defaults if one is not None]
    return [type(node).__name__] + [ast.dump(one) for one in node.decorator_list + values]


def signature(node):
    return ast.dump(node.args)


def trivial(node):
    body = node.body[1:] if documented(node.body) else node.body
    return all(isinstance(one, ast.Pass) or isinstance(one, ast.Expr) and isinstance(one.value, ast.Constant) for one in body)


def is_generator(node):
    waiting = list(node.body)
    while waiting:
        one = waiting.pop()
        if isinstance(one, (ast.Yield, ast.YieldFrom)):
            return True
        if not isinstance(one, SCOPES):
            waiting.extend(ast.iter_child_nodes(one))
    return False


def parameters(arguments):
    """Names of all parameters with their position and default."""
    found, positional = {}, arguments.posonlyargs + arguments.args
    defaults = [None] * (len(positional) - len(arguments.defaults)) + list(arguments.defaults)
    for index, one in enumerate(positional):
        found[one.arg] = (index, defaults[index])
    for one, default in zip(arguments.kwonlyargs, arguments.kw_defaults):
        found[one.arg] = (None, default)
    if arguments.vararg:
        found[arguments.vararg.arg] = (None, ast.Tuple(elts=[], ctx=ast.Load()))
    if arguments.kwarg:
        found[arguments.kwarg.arg] = (None, ast.Dict(keys=[], values=[]))
    return found


def bridge(old, new):
    """Assignments that give an old body the names of its old parameters."""
    before, after = parameters(old.args), parameters(new.args)
    places = {index: name for name, (index, _) in after.items() if index is not None}
    lines = []
    for name, (index, default) in before.items():
        if name in after:
            continue
        if index in places and places[index] not in before:
            lines.append("%s = %s" % (name, places[index]))
        elif default is not None:
            lines.append("%s = %s" % (name, ast.unparse(default)))
    return lines


def used_names(nodes):
    return {one.id for node in nodes for one in ast.walk(node) if isinstance(one, ast.Name)}


def indented(text, width):
    return textwrap.indent(text, " " * width)


class Edit:
    """Collects the changes of one new file, from the end to the start."""

    def __init__(self, module):
        self.module, self.bodies, self.members, self.appended = module, [], [], []

    def replace(self, node, text):
        self.bodies.append((node, text))

    def apply(self):
        raw = list(self.module.raw)
        jobs = [(node.body[0].lineno, node.body[0].col_offset, "body", node, text) for node, text in self.bodies]
        jobs += [(node.end_lineno + 1, -1, "member", node, text) for node, text in self.members]
        for _, _, kind, node, text in sorted(jobs, key=lambda job: job[:2], reverse=True):
            if kind == "member":
                raw[node.end_lineno : node.end_lineno] = indented(text, node.body[0].col_offset).encode("utf-8").split(b"\n")
                continue
            first = node.body[0]
            start = min([first.lineno] + [one.lineno for one in getattr(first, "decorator_list", [])])
            before = raw[start - 1][: first.col_offset]
            head = [before.rstrip()] if before.strip() else []
            width = node.col_offset + 4 if head else first.col_offset
            rest = raw[node.end_lineno - 1][node.end_col_offset :].strip(b" \t")
            tail = [rest] if rest and not rest.startswith((b"#", b";")) else []
            raw[start - 1 : node.end_lineno] = head + indented(text, width).encode("utf-8").split(b"\n") + tail
        text = b"\n".join(raw).decode("utf-8")
        if self.appended:
            # Imports first, because the other lines can need them at once.
            text = text.rstrip("\n") + "\n\n" + "\n\n".join(one[1] for one in sorted(self.appended)) + "\n"
        return text

    def append(self, node, text):
        """Append a statement of an old module, in the order it had there."""
        entry = ((not isinstance(node, (ast.Import, ast.ImportFrom)), node.lineno), text)
        if entry not in self.appended:
            self.appended.append(entry)


def old_body(origin, new):
    node, module = origin.node, origin.module
    lines = bridge(node, new)
    first = node.body[0]
    own_lines = not module.raw[first.lineno - 1][: first.col_offset].strip()
    if own_lines and not any(spans_lines(one) for one in node.body):
        start = min([first.lineno] + [one.lineno for one in getattr(first, "decorator_list", [])])
        text = textwrap.dedent(b"\n".join(module.raw[start - 1 : node.end_lineno]).decode("utf-8"))
    else:
        text = "\n".join(ast.unparse(one) for one in node.body)
    if not lines:
        return text
    if documented(node.body):
        text = "\n".join(ast.unparse(one) for one in node.body[1:]) or "pass"
    return "\n".join(lines + [text])


def supply(edit, origin, nodes, added):
    """Add what old bodies use from their old module and the new one lacks."""
    module, waiting = edit.module, sorted(used_names(nodes))
    while waiting:
        name = waiting.pop(0)
        node = origin.names.get(name)
        if name in module.names or node is None or name in added:
            continue
        added.add(name)
        text = origin.source(node)
        if isinstance(node, (ast.Import, ast.ImportFrom)):
            if getattr(node, "module", "") == "__future__":
                continue
            wanted = [one for one in node.names if (one.asname or one.name).split(".")[0] == name]
            text = ast.unparse(type(node)(**{**{field: getattr(node, field) for field in node._fields}, "names": wanted}))
        else:
            waiting.extend(sorted(used_names([node])))
        edit.append(node, text)


def changed_tests(old, new):
    before = {} if old is None else {one.key: meaning(one.node) for one in old.functions}
    found = []
    for one in new.functions:
        parts = one.key.split(".")
        named = parts[-1].startswith("test") and all(part.startswith("Test") or part.endswith("Test") or part.endswith("Tests") for part in parts[:-1])
        if named and "#" not in one.key and before.get(one.key) != meaning(one.node):
            found.append(one.key.replace(".", "::"))
    return found


def reshape(files):
    answer = {"files": {}, "restored": [], "emptied": [], "names": False, "covered": {}, "old_covered": {}, "inert": {}, "old_inert": {}, "tests": {}}
    old = {one["path"]: Module(one["path"], one["old"]) for one in files if one["old"] is not None}
    new = {one["path"]: Module(one["path"], one["new"]) for one in files if one["new"] is not None}
    keys = {path: {one.key: one for one in module.functions} for path, module in old.items()}
    fresh = {path: {one.key for one in module.functions} for path, module in new.items()}
    answer["inert"] = {path: module.inert for path, module in new.items()}
    answer["old_inert"] = {path: module.inert for path, module in old.items()}

    def origin_of(function):
        path = function.module.path
        if function.key in keys.get(path, {}):
            return keys[path][function.key]
        lost = [found[function.key] for other, found in keys.items() if other != path and function.key in found and function.key not in fresh.get(other, ())]
        return lost[0] if len(lost) == 1 else None

    for path, module in new.items():
        edit, added, needs = Edit(module), set(), []
        covered = answer["covered"].setdefault(path, [])
        for function in module.functions:
            node, origin = function.node, origin_of(function)
            if origin is None:
                if trivial(node):
                    covered.append(function.lines())
                    answer["names"] = True
                    continue
                if node.name in CONSTRUCTORS:
                    # Without its constructor an object has no attributes at all.
                    continue
                covered.append(function.lines())
                answer["names"] = True
                answer["emptied"].append([path, function.key])
                edit.replace(node, "return\nyield" if is_generator(node) else "return None")
                continue
            covered.append(function.covered(origin))
            answer["old_covered"].setdefault(origin.module.path, []).append(origin.covered(function))
            answer["names"] = answer["names"] or signature(origin.node) != signature(node)
            if meaning(origin.node) == meaning(node):
                continue
            answer["restored"].append([path, function.key])
            edit.replace(node, old_body(origin, node))
            needs.append((origin.module, origin.node.body + [default for _, default in parameters(origin.node.args).values() if default is not None]))
        before = old.get(path)
        if before is not None:
            # Old bodies and old tests can use what the change removed.
            for function in before.functions:
                if function.key in fresh[path] or "#" in function.key:
                    continue
                owner = function.key.rpartition(".")[0]
                if owner in module.classes and owner in before.classes:
                    edit.members.append((module.classes[owner], before.source(function.node)))
                elif owner or function.node.name in module.names:
                    continue
                else:
                    added.add(function.node.name)
                    edit.append(function.node, before.source(function.node))
                answer["restored"].append([path, function.key])
                answer["old_covered"].setdefault(path, []).append(function.lines())
                needs.append((before, [function.node]))
            for name, node in before.names.items():
                if name in module.names or name in added or isinstance(node, FUNCTIONS + (ast.Import, ast.ImportFrom)) or name.startswith("__"):
                    continue
                edit.append(node, before.source(node))
                added.add(name)
                answer["old_covered"].setdefault(path, []).append([node.lineno, node.end_lineno])
                needs.append((before, [node]))
        for source, nodes in needs:
            supply(edit, source, nodes, added)
        text = edit.apply()
        if text != module.text and (edit.bodies or edit.members or edit.appended):
            ast.parse(text)
            answer["files"][path] = text
    for path, module in old.items():
        if path not in new:
            # A removed module comes back whole.
            answer["files"][path] = module.text
            answer["old_covered"].setdefault(path, []).append([1, len(module.raw)])
            answer["restored"].extend([path, one.key] for one in module.functions)
    answer["tests"] = {path: changed_tests(old.get(path), module) for path, module in new.items()}
    return answer


def main():
    with open(sys.argv[1], encoding="utf-8") as question:
        files = json.load(question)
    try:
        answer = reshape(files)
    except (SyntaxError, ValueError, RecursionError, AttributeError) as problem:
        answer = {"error": "%s: %s" % (type(problem).__name__, problem)}
    with open(sys.argv[2], "w", encoding="utf-8") as output:
        json.dump(answer, output)


if __name__ == "__main__":
    main()
