"""Private pytest observer for one Reconc run."""
import json
import os

import pytest


def emit(**fields):
    with open(os.environ["RECONC_CASE_LOG"], "a", encoding="utf-8") as sink:
        sink.write(json.dumps(fields) + "\n")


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
    for entry in trace.reprentries:
        position = getattr(entry, "reprfileloc", None)
        if position:
            lines.append(f"{position.path}:{position.lineno}")
        for line in entry.lines:
            if "truncated" in line or "Full output" in line:
                return ""
            if line.startswith(("E ", "> ")):
                lines.append(line)
    if not any(line.startswith("E ") for line in lines):
        return ""
    lines.append(f"{crash.path}:{crash.lineno}: {crash.message}")
    return "\n".join(lines)


def pytest_runtest_logreport(report):
    message = diagnostic(report) if report.when == "call" and report.failed else ""
    emit(phase=report.when, id=report.nodeid, outcome=report.outcome, diagnostic=message)


def pytest_sessionfinish(exitstatus):
    emit(phase="end", status=int(exitstatus))
