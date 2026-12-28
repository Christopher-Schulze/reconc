"""Private pytest observer for one Reconc run."""
import json
import os
import re
import sys

import pytest

# pytest shortens long comparisons at low verbosity, for example with -q in
# the project settings. Only its own notice counts, not a word in a message.
SHORTENED = re.compile(r"Full output truncated|Use -v to get more diff")


def emit(**fields):
    with open(os.environ["RECONC_CASE_LOG"], "a", encoding="utf-8") as sink:
        sink.write(json.dumps(fields) + "\n")


@pytest.hookimpl(tryfirst=True)
def pytest_configure(config):
    config.option.verbose = max(config.option.verbose, 2)
    # A run that stops at the first failure hides the others.
    config.option.maxfail = 0
    if config.option.tbstyle in ("native", "line", "no"):
        config.option.tbstyle = "auto"


@pytest.hookimpl(trylast=True)
def pytest_collection_modifyitems(config, items):
    selected = set(json.loads(os.environ.get("RECONC_CASE_IDS", "[]")) or [])
    if selected:
        removed = [item for item in items if item.nodeid not in selected]
        items[:] = [item for item in items if item.nodeid in selected]
        if removed:
            config.hook.pytest_deselected(items=removed)
    emit(phase="collect", ids=[item.nodeid for item in items])


def pytest_collectreport(report):
    if report.failed:
        emit(phase="collection_error")


def diagnostic(report):
    crash = getattr(report.longrepr, "reprcrash", None)
    trace = getattr(report.longrepr, "reprtraceback", None)
    if not crash or not trace:
        return ""
    lines = []
    # An exception raised from another one carries both tracebacks.
    chain = getattr(report.longrepr, "chain", None) or [(trace, crash, None)]
    for part, _, description in chain:
        for entry in part.reprentries:
            position = getattr(entry, "reprfileloc", None)
            if position:
                lines.append(f"{position.path}:{position.lineno}")
            for line in entry.lines:
                if SHORTENED.search(line):
                    return ""
                if line.startswith(("E ", "> ")):
                    lines.append(line)
        if description:
            lines.append(description)
    if not any(line.startswith("E ") for line in lines):
        return ""
    lines.append(f"{crash.path}:{crash.lineno}: {crash.message}")
    return "\n".join(lines)


# Subtests report before the test that holds them.
parts = {}


def pytest_runtest_logreport(report):
    message = diagnostic(report) if report.when == "call" and report.failed else ""
    if hasattr(report, "context"):
        if report.failed:
            context = report.context
            name = f"{getattr(context, 'msg', None)} {sorted(dict(getattr(context, 'kwargs', None) or {}).items())!r}"
            parts.setdefault(report.nodeid, []).append((name, message))
        return
    outcome = report.outcome
    failed = parts.pop(report.nodeid, []) if report.when == "call" else []
    if failed:
        outcome = "failed"
        complete = all(text for _, text in failed) and (message or not report.failed or not report.longrepr or len(failed) > 0)
        own = [message] if message else []
        message = "\n".join([f"subtest {name}\n{text}" for name, text in failed] + own) if complete else ""
    emit(phase=report.when, id=report.nodeid, outcome=outcome, diagnostic=message)


def stable_addresses():
    """Leave out the memory address that pytest prints for an object.

    The text is only changed where the number is the identity of that object,
    so a value of the test that looks like an address stays as it is.
    """
    try:
        from _pytest.assertion import rewrite
        original = rewrite._saferepr
    except (ImportError, AttributeError):
        return

    def plain(value):
        text = original(value)
        for item in (value, getattr(value, "__self__", None)):
            if item is not None:
                text = text.replace(f" at {hex(id(item))}>", ">")
        return text

    rewrite._saferepr = plain


stable_addresses()


def outside():
    """Names a project file that was loaded from the original checkout."""
    original = os.environ.get("RECONC_ORIGINAL")
    private = os.environ.get("RECONC_PRIVATE")
    if not original or not private:
        return None
    for module in list(sys.modules.values()):
        path = getattr(module, "__file__", None)
        if not isinstance(path, str):
            continue
        path = os.path.realpath(path)
        relative = os.path.relpath(path, original)
        if relative.startswith("..") or "site-packages" in path.split(os.sep):
            continue
        if not path.startswith(private + os.sep) and os.path.exists(os.path.join(private, relative)):
            return relative
    return None


def pytest_sessionfinish(exitstatus):
    path = outside()
    if path:
        emit(phase="outside", path=path)
    emit(phase="end", status=int(exitstatus))
