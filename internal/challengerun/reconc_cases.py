"""Private pytest observer for one Reconc run."""
import gc
import hashlib
import json
import os
import re
import sys
import types

import pytest

try:
    import reconc_entry
except ImportError:
    # Only a run with marked functions has this module.
    reconc_entry = None


def take(name):
    """Read a setting once. A test can clear the environment, and a pytest
    that a test starts must not write into the log of this one."""
    return os.environ.pop(name, None)


LOG = take("RECONC_CASE_LOG")
SELECTED = set(json.loads(take("RECONC_CASE_IDS") or "[]") or [])
ORIGINAL, PRIVATE = os.environ.get("RECONC_ORIGINAL"), os.environ.get("RECONC_PRIVATE")


def restore_options():
    own = take("RECONC_CASE_OPTIONS")
    options = os.environ.get("PYTEST_ADDOPTS")
    if own and options is not None:
        options = options.replace(own, "", 1).strip()
        if options:
            os.environ["PYTEST_ADDOPTS"] = options
        else:
            del os.environ["PYTEST_ADDOPTS"]


restore_options()


def writer(encode=json.dumps, start=os.open, write=os.write, close=os.close, flags=os.O_CREAT | os.O_APPEND | os.O_WRONLY):
    # The real functions, also while a fixture replaces them.
    def emit(**fields):
        if not LOG:
            return
        handle = start(LOG, flags, 0o600)
        try:
            left = (encode(fields) + "\n").encode()
            while left:
                left = left[write(handle, left):]
        finally:
            close(handle)
    return emit


emit = writer()


@pytest.hookimpl(tryfirst=True)
def pytest_configure(config):
    config.option.verbose = max(config.option.verbose, 2)
    # A setting of its own can keep assertions short in spite of that.
    level = getattr(config, "get_verbosity", None)
    if level:
        config.get_verbosity = lambda *kind, **named: max(level(*kind, **named), 2)
    values_in_full()
    # A run that stops at the first failure hides the others.
    config.option.maxfail = 0
    # Workers of pytest-xdist would report every test twice and in any order.
    if hasattr(config.option, "numprocesses"):
        config.option.numprocesses, config.option.dist, config.option.tx = None, "no", []
    if config.option.tbstyle in ("native", "line", "no"):
        config.option.tbstyle = "auto"


# The running test and its phase, for the notes of the changed functions.
now = [""]


def running(text):
    now[0] = text
    if reconc_entry:
        reconc_entry.running(text)


@pytest.hookimpl(hookwrapper=True, tryfirst=True)
def pytest_make_collect_report(collector):
    # Code at the top of a file runs while pytest loads it, for all of its tests.
    loads = isinstance(collector, pytest.Module)
    if loads:
        running(f"{collector.nodeid} (collect)")
    yield
    if loads:
        running("")


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_logstart(nodeid):
    running(f"{nodeid} (setup)")


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_setup(item):
    running(f"{item.nodeid} (setup)")


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_call(item):
    running(f"{item.nodeid} (call)")


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_teardown(item):
    running(f"{item.nodeid} (teardown)")


@pytest.hookimpl(trylast=True)
def pytest_runtest_logfinish():
    running("")


@pytest.hookimpl(hookwrapper=True, tryfirst=True)
def pytest_fixture_setup(fixturedef):
    # A test can ask for a shared fixture while it runs. The next one then gets
    # the same value without another entry.
    before = now[0]
    if before and fixturedef.scope != "function":
        running(before.rpartition(" (")[0] + " (shared)")
    yield
    if now[0] != before:
        running(before)


@pytest.hookimpl(trylast=True)
def pytest_collection_modifyitems(config, items):
    unittest_in_full()
    if SELECTED:
        removed = [item for item in items if item.nodeid not in SELECTED]
        items[:] = [item for item in items if item.nodeid in SELECTED]
        if removed:
            config.hook.pytest_deselected(items=removed)
    emit(phase="collect", ids=[item.nodeid for item in items])


def pytest_collectreport(report):
    if report.failed:
        emit(phase="collection_error")


# What is left of a value that somebody shortened: the notices of pytest and
# unittest, and an ellipsis that stands for elements, as in [0, 1, ...] or in a
# large array. Dots inside of a sentence are no such sign.
SHORTENED = re.compile(
    r"Full output truncated|Use -v to get more diff|Diff is \d+ characters long|\[\d+ chars\]"
    r"|,\s*\.\.\.\s*[\]),}]|\[\.\.\.\]|\{\.\.\.\}|\d\.?\s+\.\.\.\s+-?\d|^(?:[\s,]*\.{2,3})+[\s,]*$"
    # The rows and columns of a table, a mask, and a text out of reprlib.
    r"|(?:^|[\s|\u2502])\u2026(?:$|[\s|\u2502])|\s\s\.\.\.\s\s|\[[^\]\n]*\s\.\.\.\s[^\[\n]*\]|(['\"]).{12}\.\.\..{13}\1", re.M)

ADDRESS = re.compile(r" at 0x([0-9A-Fa-f]+)|\bid='(\d+)'")
MOST_EXCEPTIONS, MOST_OBJECTS = 200, 100_000


def members(error):
    found = getattr(error, "exceptions", None)
    return [one for one in found if isinstance(one, BaseException)] if isinstance(found, (tuple, list)) else []


def exceptions(error):
    """Every exception that belongs to a failure, with its place in it.

    pytest leaves out a cause that was never raised, and the members of a
    group. The answer is None if there are too many to compare.
    """
    found, seen, waiting = [], set(), [("exception", error)]
    while waiting:
        place, one = waiting.pop()
        if id(one) in seen:
            found.append((place + " seen before", one))
            continue
        if len(seen) == MOST_EXCEPTIONS:
            return None
        seen.add(id(one))
        found.append((place, one))
        if one.__cause__ is not None:
            waiting.append((place + ", cause", one.__cause__))
        elif one.__context__ is not None and not one.__suppress_context__:
            waiting.append((place + ", context", one.__context__))
        waiting.extend((f"{place}, member {i}", part) for i, part in enumerate(members(one)))
    return found


def without_addresses(text, errors):
    """Leave out the memory address by which an object names itself.

    The text only changes where the number is the identity of an object in reach
    of the failure, so a value that looks like an address stays as it is.
    """
    wanted = {int(one or two, 16 if one else 10) for one, two in ADDRESS.findall(text)}
    known, queue, numbers = set(), [], {}
    if not wanted:
        return text
    for error in errors:
        queue.append(error)
        trace = error.__traceback__
        while trace:
            frame, names = trace.tb_frame, trace.tb_frame.f_code.co_names
            if not str(frame.f_globals.get("__name__")).startswith(("_pytest.", "pluggy.")):
                queue.extend(frame.f_locals.values())
                shared = [frame.f_globals[name] for name in names if name in frame.f_globals]
                queue.extend(shared)
                for module in shared:
                    if type(module) is types.ModuleType:
                        queue.extend(vars(module)[name] for name in names if name in vars(module))
            trace = trace.tb_next
    closed = (type, types.ModuleType, types.FunctionType, types.FrameType, types.TracebackType, types.CodeType)
    seen = set()
    for one in queue:
        if id(one) in seen:
            continue
        seen.add(id(one))
        if id(one) in wanted:
            known.add(id(one))
            if known == wanted:
                break
        if len(queue) < MOST_OBJECTS and not issubclass(type(one), closed):
            queue.extend(gc.get_referents(one))
        elif type(one) is types.MethodType:
            queue.append(one.__self__)

    def plain(match):
        number = int(match[1] or match[2], 16 if match[1] else 10)
        if number not in known:
            return match[0]
        # Two places with one object stay one, and two objects stay two.
        name = f"object {numbers.setdefault(number, len(numbers) + 1)}"
        return " as " + name if match[1] else f"id='{name}'"
    return ADDRESS.sub(plain, text)


def diagnostic(report, error):
    """The text that two failures must share, or nothing if it is incomplete."""
    crash = getattr(report.longrepr, "reprcrash", None)
    trace = getattr(report.longrepr, "reprtraceback", None)
    found = exceptions(error)
    if not crash or not trace or not found:
        return ""
    lines, complete = [], False
    # An exception raised from another one carries both tracebacks.
    chain = getattr(report.longrepr, "chain", None) or [(trace, crash, None)]
    for part, _, description in chain:
        for entry in part.reprentries:
            position = getattr(entry, "reprfileloc", None)
            if position:
                lines.append(f"{position.path}:{position.lineno}")
            if getattr(entry, "style", None) == "native":
                # pytest prints a group and a cause without a traceback so.
                lines.extend("".join(entry.lines).splitlines())
                complete = True
                continue
            for line in entry.lines:
                if line.startswith(("E ", "> ")):
                    lines.append(line)
                    complete = complete or line.startswith("E ")
        if description:
            lines.append(description)
    if not complete:
        return ""
    lines.append(f"{crash.path}:{crash.lineno}: {crash.message}")
    for place, one in found:
        text = "\n".join([str(one), *map(str, getattr(one, "__notes__", None) or [])])
        # An assertion can hold line breaks and signs in escaped form.
        if SHORTENED.search(text.replace("\\n", "\n").replace("\\u2026", "\u2026").replace("\\u2502", "\u2502")):
            return ""
        lines.append(f"{place}: {type(one).__module__}.{type(one).__qualname__}: {text}")
    return without_addresses("\n".join(lines), [one for _, one in found])


def beside(report, error):
    """What pytest shows next to a failure: the arguments of the functions on
    the way to it, and the captured output."""
    trace = getattr(report.longrepr, "reprtraceback", None)
    chain = getattr(report.longrepr, "chain", None) or [(trace, None, None)]
    lines = []
    for part, _, _ in chain:
        for entry in getattr(part, "reprentries", ()):
            arguments = getattr(getattr(entry, "reprfuncargs", None), "args", None) or ()
            lines.extend(f"{name} = {value}" for name, value in arguments)
    output = "\n".join(f"{name}\n{text}" for name, text in report.sections)
    if len(output) > 50_000:
        output = f"{len(output)} characters, {hashlib.sha256(output.encode('utf-8', 'replace')).hexdigest()}"
    return without_addresses("\n".join(lines), [one for _, one in exceptions(error) or []]), output


@pytest.hookimpl(hookwrapper=True, tryfirst=True)
def pytest_runtest_makereport(item, call):
    outcome = yield
    report = outcome.get_result()
    if report.when == "call" and report.failed and call.excinfo:
        # The report of a subtest is a copy that keeps this text.
        try:
            report.reconc_diagnostic = diagnostic(report, call.excinfo.value)
        except Exception:
            # The exception is a class of the project and can do anything.
            report.reconc_diagnostic = ""
        else:
            report.reconc_beside = beside(report, call.excinfo.value)


# Subtests report before the test that holds them.
parts = {}


def pytest_runtest_logreport(report):
    own = getattr(report, "reconc_diagnostic", None)
    message = own or ""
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
        # A test can also fail by itself, beside its subtests.
        complete = all(text for _, text in failed) and own != ""
        rest = [message] if message else []
        message = "\n".join([f"subtest {name}\n{text}" for name, text in failed] + rest) if complete else ""
    arguments, output = getattr(report, "reconc_beside", ("", ""))
    emit(phase=report.when, id=report.nodeid, outcome=outcome, diagnostic=message, arguments=arguments, output=output)


def values_in_full():
    """Let the assertions of pytest print whole values. Some of their lines
    ignore the verbosity. The arguments of functions stay short."""
    from _pytest._io import saferepr

    def full(value, maxsize=None, use_ascii=False):
        try:
            return ascii(value) if use_ascii else repr(value)
        except Exception as error:
            return saferepr._format_repr_exception(error, value)

    for name, module in list(sys.modules.items()):
        if name.startswith("_pytest.assertion") and hasattr(module, "saferepr"):
            module.saferepr = full


def unittest_in_full():
    """unittest shortens the values of assertEqual in two places."""
    case, util = sys.modules.get("unittest.case"), sys.modules.get("unittest.util")
    if case and util and hasattr(util, "_MAX_LENGTH"):
        case.TestCase.maxDiff = None
        util._MAX_LENGTH = sys.maxsize


def outside():
    """Names a project file that was loaded from the original checkout."""
    if not ORIGINAL or not PRIVATE:
        return None
    for module in list(sys.modules.values()):
        path = getattr(module, "__file__", None)
        if not isinstance(path, str):
            continue
        path = os.path.realpath(path)
        relative = os.path.relpath(path, ORIGINAL)
        if relative.startswith("..") or "site-packages" in path.split(os.sep):
            continue
        if not path.startswith(PRIVATE + os.sep) and os.path.exists(os.path.join(PRIVATE, relative)):
            return relative
    return None


def pytest_sessionfinish(exitstatus):
    path = outside()
    if path:
        emit(phase="outside", path=path)
    if reconc_entry and reconc_entry.lost():
        emit(phase="lost")
    emit(phase="end", status=int(exitstatus))
