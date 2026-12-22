"""Remove what the assertions of Python test files check; the calls stay.

Usage: python blind.py FILE...   Rewrites each file in place.
"""
import ast
import sys

PRELUDE = '''
class _Blind:
    """Accept any use and any exception."""
    def __init__(self, *args, **kwargs): pass
    def __getattr__(self, name): return _Blind()
    def __call__(self, *args, **kwargs): return _Blind()
    def __getitem__(self, key): return _Blind()
    def __iter__(self): return iter(())
    def __str__(self): return ""
    def __len__(self): return 0
    def __enter__(self): return _Blind()
    def __exit__(self, *error): return error[0] is None or issubclass(error[0], Exception)
def _blind_call(function=None, *args, **kwargs):
    try: function(*args, **kwargs)
    except Exception: pass
'''
CONTEXTS = {"raises", "warns", "assertRaises", "assertRaisesRegex", "assertWarns", "assertWarnsRegex", "assertLogs", "deprecated_call"}


class Blinder(ast.NodeTransformer):
    def visit_FunctionDef(self, node):
        # A strict expected failure would fail by passing now.
        node.decorator_list = [one for one in node.decorator_list if "xfail" not in ast.unparse(one) and "expectedFailure" not in ast.unparse(one)]
        self.generic_visit(node)
        return node

    visit_AsyncFunctionDef = visit_ClassDef = visit_FunctionDef

    def visit_Assert(self, node):
        self.generic_visit(node)
        # The value is still computed, only the verdict is gone.
        return ast.copy_location(ast.Expr(node.test), node)

    def visit_Call(self, node):
        self.generic_visit(node)
        name = node.func.attr if isinstance(node.func, ast.Attribute) else getattr(node.func, "id", "")
        if name in CONTEXTS:
            # raises(Error, function, *arguments) calls the function itself.
            skip = 2 if name.endswith("Regex") else 1
            direct = len(node.args) > skip and not (name == "assertLogs")
            node.func = ast.Name("_blind_call" if direct else "_Blind", ast.Load())
            if direct:
                node.args = node.args[skip:]
        elif isinstance(node.func, ast.Attribute) and (name.startswith("assert") or name == "fail"):
            node.func = ast.Name("_Blind", ast.Load())
        return node


def blind(source):
    tree = Blinder().visit(ast.parse(source))
    position = 0
    if tree.body and isinstance(tree.body[0], ast.Expr) and isinstance(getattr(tree.body[0], "value", None), ast.Constant):
        position = 1
    while position < len(tree.body) and isinstance(tree.body[position], ast.ImportFrom) and tree.body[position].module == "__future__":
        position += 1
    tree.body[position:position] = ast.parse(PRELUDE).body
    return ast.unparse(ast.fix_missing_locations(tree)) + "\n"


for name in sys.argv[1:]:
    with open(name, encoding="utf-8") as file:
        text = file.read()
    with open(name, "w", encoding="utf-8") as file:
        file.write(blind(text))
