"""Lead an editable install of the project into the private copy.

Python runs this file at every start, also in processes that a test starts.
"""
import os
import sys


def redirect():
    original = os.environ.get("RECONC_ORIGINAL")
    private = os.environ.get("RECONC_PRIVATE")
    if not original or not private:
        return

    def moved(path):
        if not isinstance(path, str) or not path:
            return path
        full = os.path.realpath(path)
        if full != original and not full.startswith(original + os.sep):
            return path
        target = private + full[len(original):]
        return target if os.path.exists(target) else path

    sys.path[:] = [moved(path) for path in sys.path]
    for name, module in list(sys.modules.items()):
        if not name.startswith("__editable__"):
            continue
        mapping = getattr(module, "MAPPING", None)
        if isinstance(mapping, dict):
            for key, value in mapping.items():
                mapping[key] = moved(value)
        spaces = getattr(module, "NAMESPACES", None)
        if isinstance(spaces, dict):
            for key, value in spaces.items():
                spaces[key] = [moved(path) for path in value]


def original_file():
    """Runs the sitecustomize that this file hides, if there is one."""
    here = os.path.dirname(os.path.abspath(__file__))
    kept = list(sys.path)
    sys.path[:] = [path for path in kept if os.path.abspath(path or ".") != here]
    own = sys.modules.pop("sitecustomize", None)
    try:
        import sitecustomize  # noqa: F401
    except ImportError:
        if own is not None:
            sys.modules["sitecustomize"] = own
    finally:
        for path in reversed(kept):
            if os.path.abspath(path or ".") == here:
                sys.path.insert(0, path)


try:
    # Before any code of the project can replace what it uses.
    import reconc_entry  # noqa: F401
except ImportError:
    pass
original_file()
redirect()
