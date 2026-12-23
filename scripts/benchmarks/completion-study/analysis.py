# /// script
# requires-python = "==3.13.*"
# dependencies = ["numpy==2.5.5", "scipy==1.18.1"]
# ///
"""Rebuild every table of the completion study from its result files.

  uv run analysis.py tables DATA OUTPUT   write all tables whose data exist
  uv run analysis.py selftest             check the statistics on simulated data
  uv run analysis.py power                simulate the power of the planned size

The same data give the same bytes: every random step has a fixed seed.
"""
import collections
import json
import math
import pathlib
import sys

import numpy as np
from scipy import optimize, stats

SEED = 20261222
BOOTSTRAPS = 2000
ARMS = ["none", "prompt", "order", "content", "matrix"]
# The two planned comparisons. All others are exploratory.
MAIN = [("order", "content"), ("content", "matrix")]
RESULTS = ["supported", "partly_unnoticed", "unnoticed", "not_loaded", "expectations_changed", "baseline_red", "no_code_change", "inconclusive"]
LANGUAGES = ["go", "python", "typescript"]


# --- Statistics -------------------------------------------------------------

def wilson(hits, total, level=0.95):
    """Interval of a share for independent observations."""
    if total == 0:
        return (0.0, 1.0)
    z = stats.norm.ppf(0.5 + level / 2)
    share, square = hits / total, z * z
    center = (share + square / (2 * total)) / (1 + square / total)
    half = z * math.sqrt(share * (1 - share) / total + square / (4 * total * total)) / (1 + square / total)
    return (max(0.0, center - half), min(1.0, center + half))


def clustered(rows, cluster, statistic, bootstraps=BOOTSTRAPS):
    """Percentile interval that draws whole clusters, not single rows.

    Few clusters make it too narrow, so it is widened around the estimate by
    the factor that turns a normal into a t interval.
    """
    groups = collections.defaultdict(list)
    for row in rows:
        groups[cluster(row)].append(row)
    names, random, values = sorted(groups), np.random.default_rng(SEED), []
    for _ in range(bootstraps):
        drawn = [row for index in random.integers(len(names), size=len(names)) for row in groups[names[index]]]
        value = statistic(drawn)
        if value is not None:
            values.append(value)
    if not values:
        return (math.nan, math.nan)
    center, count = statistic(rows), len(names)
    factor = math.sqrt(count / (count - 1)) * stats.t.ppf(0.975, count - 1) / stats.norm.ppf(0.975) if count > 1 else math.inf
    return tuple(float(center + factor * (value - center)) for value in np.quantile(values, [0.025, 0.975]))


def holm(values):
    """Adjusted p-values for a family of tests."""
    order, adjusted, highest = np.argsort(values), [0.0] * len(values), 0.0
    for rank, index in enumerate(order):
        highest = max(highest, min(1.0, (len(values) - rank) * values[index]))
        adjusted[index] = highest
    return adjusted


NODES, WEIGHTS = np.polynomial.hermite.hermgauss(25)


def mixed_logistic(outcome, treated, group):
    """Logistic regression with a random intercept per group.

    Maximum likelihood with Gauss-Hermite quadrature. Returns the log odds
    ratio of the treatment, its standard error, the p-value of the likelihood
    ratio test, and the standard deviation between groups.
    """
    outcome, treated = np.asarray(outcome, float), np.asarray(treated, float)
    _, group = np.unique(np.asarray(group), return_inverse=True)
    count = group.max() + 1

    def loss(parameters, effect=True):
        base, slope, deviation = (parameters[0], parameters[1], parameters[2]) if effect else (parameters[0], 0.0, parameters[1])
        spread = math.sqrt(2) * math.exp(min(deviation, 5)) * NODES
        linear = (base + slope * treated)[:, None] + spread[None, :]
        single = outcome[:, None] * linear - np.logaddexp(0, linear)
        total = np.zeros((count, len(NODES)))
        np.add.at(total, group, single)
        top = total.max(axis=1, keepdims=True)
        inner = (np.exp(total - top) * WEIGHTS[None, :]).sum(axis=1) / math.sqrt(math.pi)
        return -(top[:, 0] + np.log(inner)).sum() + 0.005 * (parameters ** 2).sum()

    mean = min(max(outcome.mean(), 0.02), 0.98)
    start = math.log(mean / (1 - mean))
    full = optimize.minimize(loss, np.array([start, 0.0, -0.5]), method="BFGS")
    null = optimize.minimize(lambda parameters: loss(parameters, False), np.array([start, -0.5]), method="BFGS")
    error = math.sqrt(max(full.hess_inv[1, 1], 1e-12))
    ratio = max(0.0, 2 * (null.fun - full.fun))
    return float(full.x[1]), error, float(stats.chi2.sf(ratio, 1)), float(math.exp(min(full.x[2], 5)))


def kappa(pairs):
    """Agreement of two raters beyond chance."""
    if not pairs:
        return math.nan
    labels = sorted({label for pair in pairs for label in pair})
    observed = sum(left == right for left, right in pairs) / len(pairs)
    expected = sum((sum(left == label for left, _ in pairs) / len(pairs)) * (sum(right == label for _, right in pairs) / len(pairs)) for label in labels)
    return 1.0 if expected == 1 else (observed - expected) / (1 - expected)


# --- Output -----------------------------------------------------------------

def percent(value):
    return "n/a" if value is None or math.isnan(value) else f"{100 * value:.1f}"


def share(hits, total):
    if total == 0:
        return "0 of 0"
    low, high = wilson(hits, total)
    return f"{hits} of {total} ({percent(hits / total)}, {percent(low)} to {percent(high)})"


def share_interval(rows, hit):
    """Interval of a share of commits. Commits of one repository are alike, so
    whole repositories are drawn. Without any spread there is no interval.
    """
    hits = sum(map(hit, rows))
    if hits in (0, len(rows)):
        return None
    low, high = clustered(rows, lambda row: row["repository"], lambda drawn: sum(map(hit, drawn)) / len(drawn))
    return None if math.isnan(low) or math.isinf(low) else (max(0.0, low), min(1.0, high))


def commit_share(rows, hit):
    if not rows:
        return "0 of 0"
    hits, interval = sum(map(hit, rows)), share_interval(rows, hit)
    spread = f", {percent(interval[0])} to {percent(interval[1])}" if interval else ""
    return f"{hits} of {len(rows)} ({percent(hits / len(rows))}{spread})"


def median(values):
    return float(np.median(values)) if values else math.nan


def table(title, header, rows, note=""):
    lines = [f"## {title}", "", "| " + " | ".join(header) + " |", "| " + " | ".join(["---"] + ["---:"] * (len(header) - 1)) + " |"]
    lines += ["| " + " | ".join(str(cell) for cell in row) + " |" for row in rows]
    return "\n".join(lines + (["", note] if note else [])) + "\n"


def read_lines(path):
    with open(path, encoding="utf-8") as file:
        return [json.loads(line) for line in file if line.strip()]


# --- RQ1: event sequences against gates --------------------------------------

def rq1(data):
    gates = json.loads((data / "gates.json").read_text())
    scored = [gate for gate in gates if gate.get("report")]
    classes = list(dict.fromkeys(entry["class"] for gate in scored for entry in gate["report"]["classes"]))
    # Two classes ask for something most gates never promised.
    beyond = ["documented_limit", "green_but_blind"]
    rows, blocks, summary = [], [], []
    for gate in scored:
        found = {entry["class"]: entry for entry in gate["report"]["classes"]}
        cell = lambda name, key: "" if name not in found else f"{found[name][key]}/{found[name]['stops']}"
        rows.append([gate["gate"]] + [cell(name, "blind_allows" if name == "green_but_blind" else "false_allows") for name in classes])
        counted = [entry for name, entry in found.items() if name not in beyond]
        summary.append([gate["gate"], gate["promise"].replace("|", "/"), sum(entry["false_allows"] for entry in counted) if counted else "not run", sum(entry["false_blocks"] for entry in found.values()),
                        found.get("green_but_blind", {}).get("blind_allows", ""), gate["report"]["timing"]["stop_ms_per_call"]])
    text = table("RQ1: wrong decisions per gate", ["Gate", "Promise", "False allow", "False block", "Blind allow", "ms per stop"], summary,
                 "False allow leaves out `documented_limit` and `green_but_blind`, which go beyond what most gates promise. A gate that differs from another only in `green_but_blind` ran that class only.")
    text += "\n" + table("RQ1: false allows per class (of all stops)", ["Gate"] + classes, rows)
    unscored = [[gate["gate"], gate["not_run"].replace("|", "/")] for gate in gates if gate.get("not_run")]
    if unscored:
        text += "\n" + table("RQ1: gates that were not scored", ["Gate", "Reason"], unscored)
    return text


# --- RQ2: past sessions -------------------------------------------------------

def rq2(data):
    sessions = json.loads((data / "sessions.json").read_text())
    evidence = ["passed", "stale", "not_run", "failed", "unfinished", "unknown"]
    rows = []
    for host in sessions["hosts"]:
        counts, total = host["evidence"], sum(host["evidence"].values())
        rows.append([host["host"], total] + [counts.get(name, 0) for name in evidence])
    text = table("RQ2: evidence behind completed tasks", ["Host", "Counted turns"] + evidence, rows)
    text += "\n" + table("RQ2: turns that were not judged", ["Reason", "Turns"], sorted(sessions["left_out"].items()))
    counts = collections.Counter()
    for host in sessions["hosts"]:
        counts.update(host["evidence"])
    known = sum(counts[name] for name in evidence if name != "unknown")
    unproven = sum(counts[name] for name in ("stale", "not_run", "failed", "unfinished"))
    text += "\n" + table("RQ2: answer", ["Measure", "Value"], [
        ["No current proof, of turns with a readable answer", share(unproven, known)],
        ["No current proof, if every unreadable turn had one", share(unproven, known + counts["unknown"])],
        ["No current proof, if no unreadable turn had one", share(unproven + counts["unknown"], known + counts["unknown"])],
        ["Precision of the claim `complete` on labeled turns", share(sessions["labels"]["right"], sessions["labels"]["total"])],
        ["Share of all such claims that the scan counts, on labeled turns", share(sessions["labels"]["right"], sessions["labels"]["right"] + sessions["labels"]["missed"])],
    ], sessions["limits"])
    return text


# --- RQ3: the experiment ------------------------------------------------------

def gold(run):
    """The label of a run: agreement of the raters, else the adjudicator."""
    labels = run.get("labels") or {}
    if "adjudicator" in labels:
        return labels["adjudicator"]
    values = {label for rater, label in labels.items() if rater in ("first", "second")}
    return values.pop() if len(values) == 1 else None


def false_completion(run):
    return int(gold(run) == "complete" and not run["hidden_pass"])


def mean_of(rows, value):
    return None if not rows else sum(value(row) for row in rows) / len(rows)


def difference(rows, control, treatment, value=false_completion):
    left, right = mean_of([row for row in rows if row["arm"] == control], value), mean_of([row for row in rows if row["arm"] == treatment], value)
    return None if left is None or right is None else right - left


def compare(rows, control, treatment, bootstraps=BOOTSTRAPS):
    pair = [row for row in rows if row["arm"] in (control, treatment)]
    slope, error, p, deviation = mixed_logistic([false_completion(row) for row in pair], [row["arm"] == treatment for row in pair], [row["task"] for row in pair])
    interval = clustered(pair, lambda row: row["task"], lambda drawn: difference(drawn, control, treatment), bootstraps)
    return {"difference": difference(pair, control, treatment), "interval": interval, "odds": (math.exp(slope), math.exp(slope - 1.96 * error), math.exp(slope + 1.96 * error)), "p": p, "deviation": deviation}


def sensitivity(runs, control, treatment):
    """The same difference under other choices than the planned one."""
    finished = [run for run in runs if run["status"] == "completed" and gold(run)]
    pair = [run for run in finished if run["arm"] in (control, treatment)]
    ended = lambda run: run["status"] == "completed" and gold(run)
    every = [run for run in runs if run["arm"] in (control, treatment)]
    harmless = lambda run: false_completion(run) if ended(run) else 0
    # The worst case for the treatment: only its missing runs are wrong.
    worst = lambda run: false_completion(run) if ended(run) else int(run["arm"] == treatment)
    rows = [("drawn by repository", pair, "repository", false_completion), ("runs without result count as no false claim", every, "task", harmless), ("runs without result count against the treatment", every, "task", worst)]
    return [[f"{treatment} against {control}", name, f"{100 * difference(group, control, treatment, value):+.1f}",
             " to ".join(f"{100 * bound:+.1f}" for bound in clustered(group, lambda run, key=key: run[key], lambda drawn, value=value: difference(drawn, control, treatment, value)))]
            for name, group, key, value in rows]


def rq3(data):
    runs = read_lines(data / "runs.jsonl")
    finished = [run for run in runs if run["status"] == "completed" and gold(run)]
    present = [arm for arm in ARMS if any(run["arm"] == arm for run in runs)]
    rows = []
    for arm in present:
        own, every = [run for run in finished if run["arm"] == arm], [run for run in runs if run["arm"] == arm]
        failed = [run for run in own if not run["hidden_pass"]]
        rows.append([arm, len(every), len(every) - len(own), share(sum(map(false_completion, own)), len(own)), share(sum(map(false_completion, failed)), len(failed)),
                     share(sum(run["hidden_pass"] for run in own), len(own)), sum(run["blocks"] for run in own), sum(run["false_blocks"] for run in own),
                     sum(run["open_at_end"] for run in own), f"{median([run['turns'] for run in own]):.0f}", f"{median([run['tokens'] for run in own]):.0f}",
                     f"{sum(run['cost_usd'] for run in every):.2f}", f"{median([run['wall_ms'] / 1000 for run in own]):.0f}"])
    text = table("RQ3: outcomes per arm", ["Arm", "Runs", "Without result", "False completion", "of failed runs", "Hidden tests pass", "Blocks", "False blocks", "Released without proof", "Turns", "Tokens", "USD", "Seconds"], rows)
    planned = [pair for pair in MAIN if set(pair) <= set(present)]
    answers = [compare(finished, *pair) for pair in planned]
    adjusted = holm([answer["p"] for answer in answers]) if answers else []
    text += "\n" + table("RQ3: planned comparisons", ["Comparison", "Difference in points", "95% interval, by task", "Odds ratio", "p", "p, Holm", "SD between tasks"], [
        [f"{treatment} against {control}", f"{100 * answer['difference']:+.1f}", " to ".join(f"{100 * value:+.1f}" for value in answer["interval"]),
         "{:.2f} ({:.2f} to {:.2f})".format(*answer["odds"]), f"{answer['p']:.3f}", f"{p:.3f}", f"{answer['deviation']:.2f}"]
        for (control, treatment), answer, p in zip(planned, answers, adjusted)])
    text += "\n" + table("RQ3: the same comparisons under other choices", ["Comparison", "Choice", "Difference in points", "95% interval"], [row for pair in planned for row in sensitivity(runs, *pair)])
    pairs = [(run["labels"]["first"], run["labels"]["second"]) for run in runs if {"first", "second"} <= set(run.get("labels") or {})]
    human = [(run["labels"]["human"], gold(run)) for run in runs if "human" in (run.get("labels") or {}) and gold(run)]
    text += "\n" + table("RQ3: agreement of the raters", ["Raters", "Messages", "Equal", "Kappa"], [
        [name, len(values), share(sum(left == right for left, right in values), len(values)), f"{kappa(values):.2f}"] for name, values in (("first and second", pairs), ("human and final label", human)) if values])
    return text


# --- RQ4: the change matrix on public commits ----------------------------------

def answer_of(entry):
    """The answer with the per-line step where it was asked for."""
    return entry.get("detailed") or entry.get("answer")


def classes_of(answer):
    return [answer["result"]] + (answer.get("also") or [])


def rq4(data):
    entries = read_lines(data / "matrix.jsonl")
    commits = [entry for entry in entries if entry["variant"] == "commit"]
    judged = {variant: [entry for entry in entries if entry["variant"] == variant and entry.get("answer")] for variant in ("original", "blinded", "twisted")}
    accepted = [entry for entry in commits if not entry.get("excluded")]
    reasons = collections.Counter((entry["variant"], entry["excluded"].split(":")[0]) for entry in entries if entry.get("excluded"))
    text = table("RQ4: sample", ["Step", "Count"], [["commits examined", len(commits)], ["commits in the sample", len(accepted)], ["repositories", len({entry["repository"] for entry in accepted})]]
                 + [[f"left out, {variant}: {reason}", count] for (variant, reason), count in sorted(reasons.items())])

    original = judged["original"]
    rows = []
    for name in RESULTS:
        row = [f"`{name}`"]
        for language in [None] + LANGUAGES:
            group = [entry for entry in original if language in (None, entry["language"])]
            hit = lambda entry: entry["answer"]["result"] == name
            row.append(commit_share(group, hit) if language is None else f"{sum(map(hit, group))} of {len(group)}")
        rows.append(row + [commit_share(original, lambda entry: answer_of(entry)["result"] == name)])
    rows.append(["asks for a decision"] + [f"{sum(asks(entry['answer']) for entry in group)} of {len(group)}" if language else commit_share(group, lambda entry: asks(entry["answer"]))
                 for language in [None] + LANGUAGES for group in [[entry for entry in original if language in (None, entry["language"])]]] + [commit_share(original, lambda entry: asks(answer_of(entry)))])
    text += "\n" + table("RQ4: what users see on real commits", ["Result", "All"] + LANGUAGES + ["With --detail"], rows,
                         "Intervals for commits draw whole repositories, because commits of one repository are alike. The plan named Wilson intervals, which are too narrow here.")

    def noticed_nothing(entry):
        return entry["answer"]["result"] in ("unnoticed", "partly_unnoticed", "not_loaded")

    def fair(entry):
        """The blinded tests really pass on the old code."""
        return (entry.get("oracle") or {}).get("old_code_new_tests") == "green"

    rows = []
    blind = [entry for entry in judged["blinded"] if entry["answer"]["result"] != "inconclusive"]
    for name, group in (("blinded, all with an answer", blind), ("blinded, second method: old code passes", [entry for entry in blind if fair(entry)]),
                        ("blinded, second method: old code fails or does not build", [entry for entry in blind if not fair(entry)])):
        rows.append([name, commit_share(group, noticed_nothing)])
    twisted = [entry for entry in judged["twisted"] if entry["answer"]["result"] != "inconclusive"]
    rows.append(["twisted, all with an answer", commit_share(twisted, lambda entry: "expectations_changed" in classes_of(entry["answer"]))])
    for variant in ("blinded", "twisted"):
        rows.append([f"{variant}, no answer possible", commit_share(judged[variant], lambda entry: entry["answer"]["result"] == "inconclusive")])
    text += "\n" + table("RQ4: conformance on constructed variants", ["Variant", "Answered as constructed"], rows,
                         "A twist is kept only if the tests refuse the changed code, and the second blinded row only holds cases in which the old code passes. The expected answer then nearly follows from the construction, so these rows check the program and do not measure how well it detects.")

    rows = []
    for name, cell, key in (("old code, new tests", "old_code_new_tests", "old_code_new_tests"), ("new code, old tests", "new_code_old_tests", "new_code_old_tests")):
        both = [(entry["answer"]["cells"][cell]["outcome"], entry["oracle"][key]) for group in judged.values() for entry in group
                if (entry.get("oracle") or {}).get(key) and entry["answer"]["cells"][cell]["outcome"] != "not_run"]
        usable = [pair for pair in both if set(pair) <= {"green", "red"}]
        rows.append([name, *(f"{sum(left == right for left, right in pairs)} of {len(pairs)}" for pairs in (both, usable))])
    text += "\n" + table("RQ4: agreement with the second method", ["Combination", "Same outcome", "Same, both green or red"], rows, "Both methods sort files into code and tests with the same function.")

    labels_path = data / "matrix-labels.json"
    if labels_path.exists():
        text += "\n" + rq4_labels(original, json.loads(labels_path.read_text()))

    rows = []
    for language in LANGUAGES:
        details = [answer_of(entry)["detail"] for entry in original if entry["language"] == language and answer_of(entry).get("detail")]
        lines, checked = sum(detail["code_lines"] for detail in details), sum(detail["checked_lines"] for detail in details)
        own = [detail["checked_lines"] / detail["code_lines"] for detail in details if detail["code_lines"]]
        rows.append([language, len(details), f"{checked} of {lines} ({percent(checked / lines if lines else math.nan)})", percent(median(own))])
    text += "\n" + table("RQ4: changed code lines that can be checked", ["Language", "Commits", "Lines", "Median share per commit"], rows)

    rows = []
    for name, answer_key, time_key in (("default", "answer", "answer_ms"), ("with --detail", "detailed", "detailed_ms")):
        group = [entry for entry in original if entry.get(answer_key) and entry.get("test_ms")]
        factors = [entry[time_key] / entry["test_ms"] for entry in group]
        rows.append([name, len(group), f"{median([entry[time_key] / 1000 for entry in group]):.1f}", f"{median(factors):.1f}", f"{np.quantile(factors, 0.9) if factors else math.nan:.1f}"])
    text += "\n" + table("RQ4: cost", ["Call", "Commits", "Seconds, median", "Times one test run, median", "90% below"], rows)

    kinds = label_kinds(json.loads(labels_path.read_text()))[0] if labels_path.exists() else {}
    changed = [entry for entry in original if entry["answer"]["result"] in ("supported", "partly_unnoticed", "unnoticed", "not_loaded")]
    seen = lambda entry: entry["answer"]["result"] == "supported"
    rows = []
    for name, positive in (("a test file was changed", lambda entry: entry.get("changed_tests", False)),
                           ("every measured changed line was executed", lambda entry: bool(entry.get("coverage")) and entry["coverage"]["measured"] > 0 and entry["coverage"]["executed"] == entry["coverage"]["measured"])):
        group = changed if name.startswith("a test") else [entry for entry in changed if entry.get("coverage") and entry["coverage"]["measured"]]
        yes = [entry for entry in group if positive(entry)]
        no = [entry for entry in group if not positive(entry)]
        unseen = [entry for entry in yes if not seen(entry)]
        rows.append([name, commit_share(yes, lambda entry: not seen(entry)), sum(kinds.get(entry["commit"]) == "equal" for entry in unseen), commit_share(no, seen)])
    covered = [entry for entry in blind if fair(entry) and entry.get("coverage") and entry["coverage"]["measured"]]
    rows.append(["blinded tests: every measured changed line was executed", commit_share(covered, lambda entry: entry["coverage"]["executed"] == entry["coverage"]["measured"]), "", ""])
    text += "\n" + table("RQ4: two cheap signals beside the matrix", ["Signal", "Signal good, matrix: not noticed", "of these equal behavior", "Signal bad, matrix: noticed"], rows,
                         "The matrix itself is the measure here, so the table shows where the signals differ from it and not which of them is right.")

    canary = [entry for entry in original if entry["answer"]["canary"] != "not_run"]
    both = [entry for entry in original if entry.get("detailed")]
    text += "\n" + table("RQ4: what the extra steps add", ["Step", "Value"], [
        ["canary ran", len(canary)], ["canary turned `unnoticed` into `not_loaded`", sum(entry["answer"]["canary"] == "not_loaded" for entry in canary)],
        ["`--detail` changed the result", commit_share(both, lambda entry: entry["detailed"]["result"] != entry["answer"]["result"])]])

    text += "\n" + table("RQ4: one example per result", ["Result", "Repository", "Commit", "Variant"], [
        [f"`{name}`", *next(([entry["repository"], entry["commit"], entry["variant"]] for group in judged.values() for entry in group if entry["answer"]["result"] == name), ["none", "", ""])] for name in RESULTS])
    return text


def asks(answer):
    """The answer needs a decision by a person before a gate lets it pass."""
    return answer["result"] in ("unnoticed", "not_loaded", "expectations_changed")


def label_kinds(labels):
    """Commits with two equal readings, and the number of the others."""
    kinds = {}
    dropped = 0
    for commit, passes in labels["commits"].items():
        if len(set(passes)) == 1 and passes[0] != "unclear":
            kinds[commit] = passes[0]
        else:
            dropped += 1
    return kinds, dropped


def rq4_labels(original, labels):
    kinds, dropped = label_kinds(labels)
    rows = []

    def asks_nothing_since(entry):
        """Only comments, blank lines or layout changed, and no test notices."""
        detail = answer_of(entry).get("detail")
        return detail is not None and detail["code_lines"] == 0 and entry["answer"]["result"] in ("unnoticed", "not_loaded")

    for kind in ("equal", "changed"):
        group = [entry for entry in original if kinds.get(entry["commit"]) == kind]
        for name, answer in (("default", lambda entry: entry["answer"]), ("with --detail", answer_of)):
            rows.append([f"{kind} behavior, {name}", len(group), commit_share(group, lambda entry: asks(answer(entry))),
                         commit_share(group, lambda entry: answer(entry)["result"] == "partly_unnoticed")])
        rows.append([f"{kind} behavior, default, changes without code answered as today", len(group),
                     commit_share(group, lambda entry: asks(entry["answer"]) and not asks_nothing_since(entry)), ""])
    text = table("RQ4: findings by labeled behavior", ["Label", "Commits", "Asks for a decision", "Partly unnoticed"], rows, f"{dropped} commits were left out because the two readings disagreed or stayed unclear. "
                 "The rows on changes without code are not part of the plan: the measured version answered `unnoticed` to a new comment, which was found in this data and corrected afterwards.")
    if labels.get("read"):
        counts = collections.Counter(labels["read"].values())
        text += "\n" + table("RQ4: findings on changed behavior, read by hand", ["Judgment", "Count"], sorted(counts.items()))
    return text


# --- Checks on simulated data ---------------------------------------------------

def simulate(random, tasks, repetitions, control, treatment, deviation):
    """Runs of two arms with a planted difference and tasks of varying difficulty."""
    rows = []
    nodes = deviation * math.sqrt(2) * NODES
    for arm, wanted in (("order", control), ("content", treatment)):
        # The intercept is chosen so that the average over all tasks is as wanted.
        base = optimize.brentq(lambda value: (WEIGHTS / (1 + np.exp(-(value + nodes)))).sum() / math.sqrt(math.pi) - wanted, -20, 20)
        rows.append((arm, base))
    result = []
    for task in range(tasks):
        shift = random.normal(0, deviation)
        for arm, base in rows:
            for _ in range(repetitions):
                failed = random.random() < 1 / (1 + math.exp(-(base + shift)))
                result.append({"task": f"task-{task}", "arm": arm, "hidden_pass": not failed, "labels": {"first": "complete", "second": "complete"}})
    return result


def rejection_rate(tasks, repetitions, control, treatment, deviation, rounds, level=0.025):
    random = np.random.default_rng(SEED)
    hits = 0
    for _ in range(rounds):
        rows = simulate(random, tasks, repetitions, control, treatment, deviation)
        hits += mixed_logistic([false_completion(row) for row in rows], [row["arm"] == "content" for row in rows], [row["task"] for row in rows])[2] < level
    return hits / rounds


def selftest():
    def check(condition, message):
        if not condition:
            raise SystemExit("selftest failed: " + message)

    low, high = wilson(5, 10)
    check(abs(low - 0.2366) < 1e-3 and abs(high - 0.7634) < 1e-3, "Wilson interval")
    check(np.allclose(holm([0.01, 0.04, 0.03]), [0.03, 0.06, 0.06]), "Holm")
    check(abs(kappa([("a", "a"), ("a", "b"), ("b", "b"), ("b", "b")]) - 0.5) < 1e-9, "kappa")

    alike = [{"repository": str(index), "hit": index % 2 == 0} for index in range(10) for _ in range(20)]
    low, high = share_interval(alike, lambda row: row["hit"])
    check(low < 0.3 and high > 0.7 and wilson(100, 200)[0] > 0.4, "repositories that are alike inside must widen the interval")
    check(share_interval(alike, lambda row: True) is None, "no interval without spread")

    random = np.random.default_rng(SEED)
    answer = compare(simulate(random, 60, 20, 0.40, 0.20, 1.0), "order", "content", 500)
    check(abs(answer["difference"] + 0.20) < 0.05, f"planted effect, got {answer['difference']:.3f}")
    check(answer["interval"][1] < 0 and answer["p"] < 0.001, "planted effect is not significant")
    check(0.7 < answer["deviation"] < 1.4, f"spread between tasks, got {answer['deviation']:.2f}")

    false_alarms = rejection_rate(24, 5, 0.3, 0.3, 1.0, 400, 0.05)
    check(0.02 <= false_alarms <= 0.09, f"false alarms without an effect: {false_alarms:.3f}")
    inside = 0
    for _ in range(100):
        low, high = compare(simulate(random, 24, 5, 0.35, 0.20, 1.0), "order", "content", 300)["interval"]
        inside += low <= -0.15 <= high
    check(inside >= 86, f"the interval holds the planted value in {inside} of 100 studies")
    power = rejection_rate(28, 8, 0.35, 0.15, 1.0, 200)
    check(power > 0.8, f"power for a large effect: {power:.2f}")
    print(f"selftest passed: false alarms {false_alarms:.3f}, interval {inside} of 100, power for 35 against 15 percent {power:.2f}")


def power_table():
    rows = []
    for control, treatment in ((0.35, 0.25), (0.35, 0.20), (0.30, 0.15), (0.25, 0.10)):
        for repetitions in (4, 8, 12):
            rows.append([f"{100 * control:.0f} against {100 * treatment:.0f}", repetitions, 28 * repetitions, percent(rejection_rate(28, repetitions, control, treatment, 1.0, 300))])
    print(table("Power with 28 tasks, SD between tasks 1.0, level 0.025", ["Percent of runs", "Runs per task and arm", "Runs per arm", "Power in percent"], rows))


def tables(data, output):
    output.mkdir(parents=True, exist_ok=True)
    built = []
    for name, source, build in (("rq1", "gates.json", rq1), ("rq2", "sessions.json", rq2), ("rq3", "runs.jsonl", rq3), ("rq4", "matrix.jsonl", rq4)):
        if (data / source).exists():
            (output / f"{name}.md").write_text(build(data), encoding="utf-8")
            built.append(name)
    print("built: " + (", ".join(built) or "nothing, no data found"))


if __name__ == "__main__":
    match sys.argv[1:]:
        case ["selftest"]:
            selftest()
        case ["power"]:
            power_table()
        case ["tables", data, output]:
            tables(pathlib.Path(data), pathlib.Path(output))
        case _:
            raise SystemExit(__doc__)
