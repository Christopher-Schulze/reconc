"""Insert an observable stop at the start of changed Python functions."""
import ast
import json
import sys


def definitions(text):
    found = {}
    outside = {}

    def visit(body, prefix):
        for node in body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
                found[prefix + node.name] = node
            elif isinstance(node, ast.ClassDef):
                outside[prefix + node.name] = (node.lineno, [ast.dump(b) for b in node.bases])
                visit(node.body, prefix + node.name + ".")
            elif isinstance(node, (ast.Assign, ast.AnnAssign)):
                targets = node.targets if isinstance(node, ast.Assign) else [node.target]
                for target in targets:
                    outside[prefix + ast.unparse(target)] = (node.lineno, ast.dump(node))

    visit(ast.parse(text or "").body, "")
    return found, outside


def instrument(files):
    answer = {"files": {}, "restored": [], "emptied": [], "unmeasured": []}
    for pair in files:
        path = pair["path"]
        if path.split("/")[-1].startswith("test_") or path.endswith("_test.py"):
            continue
        old, before = definitions(pair["old"])
        new, after = definitions(pair["new"])
        for key, (line, value) in after.items():
            if before.pop(key, (0, None))[1] != value:
                answer["unmeasured"].append(f"{path}:{line} {key}")
        for key, (line, _) in before.items():
            answer["unmeasured"].append(f"{path}:{line} deleted {key}")
        raw = (pair["new"] or "").encode()
        lines = raw.splitlines(keepends=True)
        for key, node in reversed(list(new.items())):
            previous = old.pop(key, None)
            if previous and ast.dump(previous) == ast.dump(node):
                continue
            statement = node.body[0]
            offset = sum(map(len, lines[:statement.lineno - 1])) + statement.col_offset
            label = f"{key} {path}:{node.lineno}"
            stop = (f"__import__('pathlib').Path({marker!r}).write_bytes({label.encode()!r}); "
                    "__import__('os')._exit(86); ")
            raw = raw[:offset] + stop.encode() + raw[offset:]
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
