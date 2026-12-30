"""Let changed Python functions note which test enters them."""
import ast
import json
import os
import re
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


BLOCKS = tuple(getattr(ast, name) for name in (
    "FunctionDef", "AsyncFunctionDef", "ClassDef", "If", "For", "AsyncFor", "While", "With", "AsyncWith", "Try",
    "TryStar", "Match") if hasattr(ast, name))


def insert(raw, lines, before, first, text):
    """Put a call behind the statement before, or else in front of the first one.

    Lines keep their numbers, except in front of a statement with a block,
    which has to start its own line.
    """
    def position(line, column):
        return sum(map(len, lines[:line - 1])) + column

    if before is not None:
        end = position(before.end_lineno, before.end_col_offset)
        return raw[:end] + b"; " + text + raw[end:]
    if not isinstance(first, BLOCKS):
        start = position(first.lineno, first.col_offset)
        return raw[:start] + text + b"; " + raw[start:]
    line = min([first.lineno, *(part.lineno for part in getattr(first, "decorator_list", []))])
    start = position(line, 0)
    return raw[:start] + lines[line - 1][:first.col_offset] + text + b"\n" + raw[start:]


def docstring(node):
    """A string is the documentation of its owner only as the first statement."""
    return node.body[0] if ast.get_docstring(node, clean=False) is not None else None


def head(tree):
    """The last statement that has to stay at the start of a file."""
    last = docstring(tree)
    for node in tree.body[0 if last is None else 1:]:
        if not isinstance(node, ast.ImportFrom) or node.module != "__future__":
            break
        last = node
    return last


def reused(node):
    """A cache hands the result of one test to the next, without an entry."""
    return any(re.search("cache|memo|once|singleton", ast.unparse(part), re.I) for part in node.decorator_list)


# A Python that was started without the environment of the run has not loaded
# the note yet. Nothing here may break the program.
LOADER = "exec(" + repr(f"""try:
    _reconc_entry
except NameError:
    import builtins
    try:
        with open({os.path.join(os.path.dirname(marker), "reconc_entry.py")!r}, encoding="utf-8") as source:
            exec(source.read(), {{"__name__": "reconc_entry"}})
    except Exception:
        builtins._reconc_entry = lambda *_: None
""") + ", {})"


def whole_files(files, present, missing):
    """What the files hold that only one version of the project has: functions, and
    the statements around them by directory. A renamed file keeps both, and another
    directory only leaves the functions as they are."""
    functions, statements = {}, set()
    for pair in files:
        if pair[present] and not pair[missing]:
            inside, outside = definitions(pair[present])
            for key, node in inside.items():
                functions.setdefault(key, set()).add(ast.dump(node))
            for key, (_, value) in outside.items():
                statements.add((os.path.dirname(pair["path"]), key, str(value)))
    return functions, statements


def stays(files, path, key, value):
    return (os.path.dirname(path), key, str(value)) in files[1]


def instrument(files):
    answer = {"files": {}, "restored": [], "emptied": [], "unmeasured": []}
    left, arrived = whole_files(files, "old", "new"), whole_files(files, "new", "old")
    for pair in files:
        path = pair["path"]
        if path.split("/")[-1].startswith("test_") or path.endswith("_test.py"):
            continue
        old, before = definitions(pair["old"])
        new, after = definitions(pair["new"])
        for key, (line, value) in after.items():
            known = before.pop(key, None)
            if known is None and (key.endswith(" signature") or not pair["old"] and stays(left, path, key, value)):
                continue
            if known is None or known[1] != value:
                answer["unmeasured"].append(f"{path}:{line} {key}")
        for key, (line, value) in before.items():
            if not key.endswith(" signature") and (pair["new"] or not stays(arrived, path, key, value)):
                answer["unmeasured"].append(f"{path}:{line} deleted {key}")
        raw = (pair["new"] or "").encode()
        lines = raw.splitlines(keepends=True)
        marked = []
        for key, node in sorted(new.items(), key=lambda item: item[1].lineno, reverse=True):
            previous = old.pop(key, None)
            if previous and ast.dump(previous) == ast.dump(node):
                continue
            if not pair["old"] and ast.dump(node) in left[0].get(key, ()):
                continue
            note = f"_reconc_entry({key + ' ' + path + ':' + str(node.lineno)!r}{', True' if reused(node) else ''})"
            raw = insert(raw, lines, docstring(node), node.body[0], note.encode())
            marked.append([path, key])
        for key, node in old.items():
            if pair["new"] or ast.dump(node) not in arrived[0].get(key, ()):
                answer["emptied"].append([path, key])
        if not marked:
            continue
        tree = ast.parse(pair["new"])
        raw = insert(raw, lines, head(tree), tree.body[0], LOADER.encode())
        try:
            compile(raw, path, "exec", dont_inherit=True)
        except SyntaxError:
            # Reconc then lists the whole file as not measured.
            continue
        answer["restored"] += marked
        answer["files"][path] = raw.decode()
    return answer


with open(sys.argv[1], encoding="utf-8") as source:
    result = instrument(json.load(source))
with open(sys.argv[2], "w", encoding="utf-8") as sink:
    json.dump(result, sink)
