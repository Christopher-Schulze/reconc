"""Insert an observable stop at the start of changed Python functions."""
import ast
import json
import sys


def definitions(text):
    found = {}
    outside = {}

    def add(target, key, value):
        name, count = key, 1
        while name in target:
            count += 1
            name = f"{key}#{count}"
        target[name] = value

    def blocks(node):
        for field in ("body", "orelse", "finalbody"):
            yield getattr(node, field, None) or []
        for handler in getattr(node, "handlers", None) or []:
            yield handler.body
        for case in getattr(node, "cases", None) or []:
            yield case.body

    def visit(body, prefix):
        for node in body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
                add(found, prefix + node.name, node)
                head = [ast.dump(part) for part in [node.args, *node.decorator_list]]
                add(outside, prefix + node.name + " signature", (node.lineno, head))
            elif isinstance(node, ast.ClassDef):
                head = [ast.dump(part) for part in [*node.bases, *node.keywords, *node.decorator_list]]
                add(outside, prefix + node.name, (node.lineno, head))
                visit(node.body, prefix + node.name + ".")
            elif isinstance(node, (ast.Assign, ast.AnnAssign)):
                targets = node.targets if isinstance(node, ast.Assign) else [node.target]
                for target in targets:
                    add(outside, prefix + ast.unparse(target), (node.lineno, ast.dump(node)))
            elif any(blocks(node)):
                # Functions can stand below a condition or a try.
                for block in blocks(node):
                    visit(block, prefix)
                head = [ast.dump(part) for part in ast.iter_child_nodes(node) if isinstance(part, ast.expr)]
                add(outside, prefix + type(node).__name__.lower() + " statement", (node.lineno, head))
            elif not (isinstance(node, ast.Expr) and isinstance(node.value, ast.Constant)):
                add(outside, prefix + ast.unparse(node).splitlines()[0][:60], (node.lineno, ast.dump(node)))

    visit(ast.parse(text or "").body, "")
    return found, outside


def mark(raw, lines, node, stop):
    """Put the stop before the first statement of a function."""
    statement = node.body[0]
    first = min([statement.lineno, *(part.lineno for part in getattr(statement, "decorator_list", []))])
    line = lines[first - 1]
    start = sum(map(len, lines[:first - 1]))
    indent = line[:len(line) - len(line.lstrip())]
    if first != node.lineno and len(indent) == statement.col_offset:
        return raw[:start] + indent + stop + b"\n" + raw[start:]
    offset = start + statement.col_offset
    return raw[:offset] + stop + b"; " + raw[offset:]


def instrument(files):
    answer = {"files": {}, "restored": [], "emptied": [], "unmeasured": []}
    # A file that only moved keeps its functions.
    moved = {}
    for pair in files:
        if pair["old"] and not pair["new"]:
            for key, node in definitions(pair["old"])[0].items():
                moved.setdefault(key, set()).add(ast.dump(node))
    for pair in files:
        path = pair["path"]
        if path.split("/")[-1].startswith("test_") or path.endswith("_test.py"):
            continue
        old, before = definitions(pair["old"])
        new, after = definitions(pair["new"])
        for key, (line, value) in after.items():
            known = before.pop(key, None)
            if known is None and key.endswith(" signature"):
                continue
            if known is None or known[1] != value:
                answer["unmeasured"].append(f"{path}:{line} {key}")
        for key, (line, _) in before.items():
            if not key.endswith(" signature"):
                answer["unmeasured"].append(f"{path}:{line} deleted {key}")
        raw = (pair["new"] or "").encode()
        lines = raw.splitlines(keepends=True)
        for key, node in sorted(new.items(), key=lambda item: item[1].lineno, reverse=True):
            previous = old.pop(key, None)
            if previous and ast.dump(previous) == ast.dump(node):
                continue
            if not pair["old"] and ast.dump(node) in moved.get(key, ()):
                continue
            label = f"{key} {path}:{node.lineno}"
            stop = (f"__import__('pathlib').Path({marker!r}).write_bytes({label.encode()!r}); "
                    "__import__('os')._exit(86)")
            raw = mark(raw, lines, node, stop.encode())
            answer["restored"].append([path, key])
        for key in old:
            answer["emptied"].append([path, key])
        if new and raw.decode() != pair["new"]:
            answer["files"][path] = raw.decode()
    return answer


with open(sys.argv[1], encoding="utf-8") as source:
    result = instrument(json.load(source))
with open(sys.argv[2], "w", encoding="utf-8") as sink:
    json.dump(result, sink)
