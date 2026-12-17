#!/usr/bin/env python3
"""Measure duplicate CI runs and the time to a CI result per PR update.

    scripts/ci-runs.py [--count N] [--workflow ci.yml]
        [--load OWNER/REPO,...] OWNER/REPO#PR ...

Each OWNER/REPO#PR names a repository and the merged pull request that
changed its CI. The script compares the N pull request updates before that
merge with the N after it, from the runs of the workflow, and prints
Markdown. --load names the other repositories whose jobs share the account's
macOS runners, to count the macOS jobs waiting when each update's macOS jobs
were queued. docs/ci-runs.md defines the measures. The script only reads
from GitHub, with `gh api`.
"""

import argparse
import json
import re
import statistics
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone

# Conclusions that give a reviewer a result. A cancelled job gives none.
CONCLUSIVE = {"success", "failure", "neutral"}

NOW = datetime.now(timezone.utc).replace(microsecond=0)


def gh(path):
    """Returns the items of a paginated GitHub list, or one object."""
    out = subprocess.run(
        ["gh", "api", "--paginate", path],
        check=True, capture_output=True, text=True).stdout
    dec = json.JSONDecoder()
    docs, i = [], 0
    while i < len(out):
        if out[i].isspace():
            i += 1
            continue
        doc, i = dec.raw_decode(out, i)
        docs.append(doc)
    if len(docs) == 1 and isinstance(docs[0], dict) and not (
            {"workflow_runs", "jobs"} & docs[0].keys()):
        return docs[0]
    items = []
    for doc in docs:
        if isinstance(doc, list):
            items += doc
        else:
            items += doc.get("workflow_runs", doc.get("jobs", []))
    return items


JOBS = {}


def fetch_jobs(repo, runs):
    """Reads the jobs of every attempt of each run into JOBS."""
    todo = [r["id"] for r in runs if r["id"] not in JOBS]
    with ThreadPoolExecutor(8) as ex:
        for rid, jobs in zip(todo, ex.map(lambda rid: gh(
                f"repos/{repo}/actions/runs/{rid}/jobs"
                "?filter=all&per_page=100"), todo)):
            JOBS[rid] = jobs


REASONS = {}


def cancel_reason(repo, job):
    """Returns why the job was cancelled, from its annotations:
    ("superseded", concurrency group), ("no runner", "") or ("other", text)."""
    if job["id"] not in REASONS:
        msgs = [a["message"] for a in gh(
            f"repos/{repo}/check-runs/{job['id']}/annotations")
            if a["annotation_level"] == "failure"]
        reason = ("other", msgs[0] if msgs else "")
        for m in msgs:
            if g := re.search(r"higher priority waiting request for (\S+)", m):
                reason = ("superseded", g.group(1))
                break
            if "not acquired by Runner" in m:
                reason = ("no runner", "")
                break
        REASONS[job["id"]] = reason
    return REASONS[job["id"]]


def ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00")) if s else None


def iso(t):
    return t.isoformat().replace("+00:00", "Z")


def minutes(a, b):
    return (b - a).total_seconds() / 60


def fmt(m):
    return "–" if m is None else f"{m:.1f}"


def med(xs):
    return statistics.median(xs) if xs else None


def os_of(job):
    labels = " ".join(job.get("labels") or []).lower()
    for name in ("macos", "ubuntu", "windows"):
        if name in labels:
            return name
    return "other"


def acquired(job):
    """Reports whether a runner picked the job up."""
    return bool(job.get("runner_name")) or bool(job.get("steps"))


def waited(job):
    """Returns when the job was queued and when it stopped waiting: when it
    started or, if no runner picked it up, when it was cancelled (or now)."""
    start = ts(job["started_at"]) if acquired(job) else None
    end = ts(job["completed_at"]) if job["status"] == "completed" else NOW
    return ts(job["created_at"]), start or end


def link(r, text=None):
    return f"[{text or r['id']}]({r['html_url']})"


class Update:
    """A pull request update: one head commit of one pull request."""

    def __init__(self, repo, pr, sha):
        self.repo, self.pr, self.sha = repo, pr, sha
        self.pr_runs, self.push_runs = [], []
        self.window, self.state = None, "ok"

    @property
    def t0(self):
        return min(ts(r["created_at"]) for r in self.pr_runs)

    def pr_jobs(self):
        return [j for r in self.pr_runs for j in JOBS[r["id"]]]

    def all_jobs(self):
        return [j for r in self.pr_runs + self.push_runs
                for j in JOBS[r["id"]]]

    def results(self):
        """Maps each job name of the PR runs to its first conclusive
        completion, or None."""
        done = {}
        for j in self.pr_jobs():
            if j["conclusion"] == "skipped":
                continue
            t = (ts(j["completed_at"]) if j["status"] == "completed"
                 and j["conclusion"] in CONCLUSIVE else None)
            prev = done.get(j["name"])
            done[j["name"]] = t if prev is None else (
                prev if t is None else min(prev, t))
        return done

    def to_result(self, names=None):
        done = self.results()
        times = [t for n, t in done.items() if names is None or n in names]
        if not times or None in times:
            return None
        return minutes(self.t0, max(times))

    def to_ubuntu(self):
        return self.to_result(
            {j["name"] for j in self.pr_jobs() if os_of(j) == "ubuntu"})

    def macos_jobs(self):
        return sum(1 for j in self.all_jobs()
                   if os_of(j) == "macos" and j.get("run_attempt", 1) == 1)

    def superseded(self, job):
        """Reports whether a newer run in the job's concurrency group
        cancelled it."""
        return (job["conclusion"] == "cancelled"
                and cancel_reason(self.repo, job)[0] == "superseded")

    def classify(self):
        done = self.results()
        if done and None not in done.values():
            self.state = "ok"
        elif any(j["status"] != "completed" for j in self.pr_jobs()):
            self.state = "pending"
        elif any(self.superseded(j) for j in self.pr_jobs()):
            self.state = "superseded"
        else:
            self.state = "missing"


def load(repo, change, workflow, count):
    default = gh(f"repos/{repo}")["default_branch"]
    tags = {t["name"] for t in gh(f"repos/{repo}/tags?per_page=100")}
    pulls = gh(f"repos/{repo}/pulls?state=all&per_page=100")
    cpr = gh(f"repos/{repo}/pulls/{change}")
    if not cpr.get("merged_at"):
        sys.exit(f"{repo}#{change} is not merged")
    boundary = ts(cpr["merged_at"])
    runs = gh(f"repos/{repo}/actions/workflows/{workflow}/runs?per_page=100")
    runs.sort(key=lambda r: r["created_at"])

    def pull_for(run):
        """Finds the PR whose head the run tested while the PR was open."""
        t, best = ts(run["created_at"]), None
        for p in pulls:
            if (p["head"]["ref"] != run["head_branch"]
                    or (p["head"]["repo"] or {}).get("full_name")
                    != (run.get("head_repository") or {}).get("full_name")
                    or minutes(ts(p["created_at"]), t) < -1
                    or p["closed_at"] and minutes(ts(p["closed_at"]), t) > 1):
                continue
            if best is None or p["created_at"] > best["created_at"]:
                best = p
        return best

    updates = {}
    for r in runs:
        if r["event"] == "pull_request":
            p = pull_for(r)
            key = (p["number"] if p else None, r["head_sha"])
            updates.setdefault(
                key, Update(repo, p, r["head_sha"])).pr_runs.append(r)
    # Branch pushes, leaving out the default branch and tags.
    pushes = [r for r in runs if r["event"] == "push"
              and r["head_branch"] != default and r["head_branch"] not in tags]
    matched = set()
    ordered = sorted(updates.values(), key=lambda u: u.t0)
    for u in ordered:
        ref = u.pr["head"]["ref"] if u.pr else u.pr_runs[0]["head_branch"]
        u.push_runs = [r for r in pushes
                       if r["head_branch"] == ref and r["head_sha"] == u.sha]
        matched |= {r["id"] for r in u.push_runs}
        if u.pr and u.pr["number"] == change:
            u.window = "change"
        else:
            u.window = "before" if u.t0 < boundary else "after"
    before = [u for u in ordered if u.window == "before"][-count:]
    after = [u for u in ordered if u.window == "after"]
    later = [r for r in runs if ts(r["created_at"]) >= boundary]
    fetch_jobs(repo, [r for u in before + after
                      for r in u.pr_runs + u.push_runs] + later)
    for u in before + after:
        u.classify()
    return dict(repo=repo, change=change, cpr=cpr, boundary=boundary,
                default=default, runs=runs, later=later, updates=ordered,
                before=before, after=after[:count], after_all=after,
                unmatched=[r for r in pushes if r["id"] not in matched])


def macos_load(repos, since):
    """Returns the macOS jobs of every workflow run in repos since since."""
    jobs = []
    for repo in repos:
        runs = gh(f"repos/{repo}/actions/runs?per_page=100"
                  f"&created=>={iso(since)}")
        fetch_jobs(repo, runs)
        jobs += [(repo, j) for r in runs for j in JOBS[r["id"]]
                 if os_of(j) == "macos"]
    return jobs


def waiting_at(load, job):
    """Counts the macOS jobs in load, and those of job's repository, that
    were waiting for a runner when job was queued."""
    t = ts(job["created_at"])
    repo = "/".join(job["html_url"].split("/")[3:5])
    n = own = 0
    for r, j in load:
        if j["id"] == job["id"]:
            continue
        a, b = waited(j)
        if a <= t < b:
            n += 1
            own += r == repo
    return n, own


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("changes", nargs="+", metavar="OWNER/REPO#PR")
    ap.add_argument("--count", type=int, default=10)
    ap.add_argument("--workflow", default="ci.yml")
    ap.add_argument("--load", default="", metavar="OWNER/REPO,...")
    args = ap.parse_args()

    data = []
    for arg in args.changes:
        repo, _, num = arg.partition("#")
        data.append(load(repo, int(num), args.workflow, args.count))
    load_jobs = None
    if args.load:
        repos = list(dict.fromkeys(
            [d["repo"] for d in data] + args.load.split(",")))
        since = min(u.t0 for d in data for u in d["before"] + d["after"])
        load_jobs = macos_load(repos, since - timedelta(hours=6))

    print(f"Data as of {iso(NOW)}; workflow `{args.workflow}`; "
          "times in minutes.\n")
    print("| Repo | Change | Merged | Updates before | Updates after |")
    print("|---|---|---|---|---|")
    for d in data:
        n = len(d["after_all"])
        short = f" ({args.count - n} short)" if n < args.count else ""
        print(f"| {d['repo']} | [#{d['change']}]({d['cpr']['html_url']}) | "
              f"{d['cpr']['merged_at']} | {len(d['before'])} | {n}{short} |")
    if len(data) > 1:
        latest = max(d["boundary"] for d in data)
        joint = [u for d in data for u in d["after_all"] if u.t0 >= latest]
        print(f"\nUpdates after every change merged ({iso(latest)}): "
              f"{len(joint)} of {args.count}; "
              + ", ".join(f"{d['repo']} "
                          f"{sum(u in d['after_all'] for u in joint)}"
                          for d in data) + ".")

    print("\n### Summary\n")
    cols = ["Repo", "Window", "Updates", "With a matching push run",
            "macOS jobs requested per update", "Median queue, Ubuntu",
            "Median queue, macOS"]
    if load_jobs is not None:
        cols.append("Median macOS jobs waiting at queue time "
                    "(account / this repo)")
    cols += ["Jobs never started (superseded / no runner / other)",
             "Median to Ubuntu result", "Median to all checks",
             "Superseded", "Pending", "Missing"]
    print("| " + " | ".join(cols) + " |")
    print("|" + "---|" * len(cols))
    for d in data:
        for w in ("before", "after"):
            us = d[w]
            if not us:
                continue
            jobs = [j for u in us for j in u.all_jobs()]
            q = {o: [minutes(ts(j["created_at"]), ts(j["started_at"]))
                     for j in jobs if os_of(j) == o and acquired(j)]
                 for o in ("ubuntu", "macos")}
            never = [cancel_reason(d["repo"], j)[0] for j in jobs
                     if j["status"] == "completed" and not acquired(j)]
            cells = [d["repo"], w, len(us), sum(1 for u in us if u.push_runs),
                     fmt(med([u.macos_jobs() for u in us])),
                     f"{fmt(med(q['ubuntu']))} (n={len(q['ubuntu'])})",
                     f"{fmt(med(q['macos']))} (n={len(q['macos'])})"]
            if load_jobs is not None:
                ws = [waiting_at(load_jobs, j) for u in us for j in u.pr_jobs()
                      if os_of(j) == "macos" and j.get("run_attempt", 1) == 1]
                cells.append(f"{fmt(med([a for a, _ in ws]))} / "
                             f"{fmt(med([b for _, b in ws]))} (n={len(ws)})")
            cells += [" / ".join(str(never.count(k)) for k in
                                 ("superseded", "no runner", "other")),
                      fmt(med([m for u in us
                               if (m := u.to_ubuntu()) is not None])),
                      fmt(med([m for u in us
                               if (m := u.to_result()) is not None]))]
            cells += [sum(u.state == s for u in us)
                      for s in ("superseded", "pending", "missing")]
            print("| " + " | ".join(map(str, cells)) + " |")

    print("\n### Median time to each job's result, and its run time\n")
    names = sorted({j["name"] for d in data for w in ("before", "after")
                    for u in d[w] for j in u.pr_jobs()})
    print("| Repo | Window | " + " | ".join(names) + " |")
    print("|---|---|" + "---|" * len(names))
    for d in data:
        for w in ("before", "after"):
            if not d[w]:
                continue
            cells = []
            for n in names:
                xs = [m for u in d[w] if (m := u.to_result({n})) is not None]
                rs = [minutes(ts(j["started_at"]), ts(j["completed_at"]))
                      for u in d[w] for j in u.pr_jobs() if j["name"] == n
                      and acquired(j) and j["conclusion"] in CONCLUSIVE]
                cells.append(f"{fmt(med(xs))} / {fmt(med(rs))} (n={len(xs)})"
                             if xs else "–")
            print(f"| {d['repo']} | {w} | " + " | ".join(cells) + " |")

    print("\n### Updates\n")
    print("| Repo | Window | PR | Base | Head | Created | Runs | "
          "To Ubuntu result | To all checks | State |")
    print("|---|---|---|---|---|---|---|---|---|---|")
    for d in data:
        for w in ("before", "after"):
            for u in d[w]:
                pr = (f"[#{u.pr['number']}]({u.pr['html_url']})"
                      if u.pr else "?")
                runs = ", ".join(
                    [link(r, f"pull_request {r['id']}") for r in u.pr_runs]
                    + [link(r, f"push {r['id']}") for r in u.push_runs])
                print(f"| {d['repo']} | {w} | {pr} | "
                      f"{u.pr['base']['ref'] if u.pr else '?'} | "
                      f"`{u.sha[:8]}` | {iso(u.t0)} | {runs} | "
                      f"{fmt(u.to_ubuntu())} | {fmt(u.to_result())} | "
                      f"{u.state} |")

    print("\n### Cancelled jobs after the change\n")
    rows = 0
    for d in data:
        owner = {r["id"]: u for u in d["after_all"] for r in u.pr_runs}
        for r in d["later"]:
            for j in JOBS[r["id"]]:
                if j["conclusion"] != "cancelled":
                    continue
                u = owner.get(r["id"])
                how = ("after it started" if acquired(j) else
                       f"after waiting {fmt(minutes(*waited(j)))} min")
                kind, text = cancel_reason(d["repo"], j)
                if kind == "superseded":
                    own = (u is not None and u.pr is not None and
                           re.fullmatch(rf".*\D{u.pr['number']}", text))
                    why = (f"by a newer run in concurrency group `{text}`, "
                           + ("this PR's group" if own else
                              "**not this PR's group**"))
                elif kind == "no runner":
                    why = "for want of a runner"
                else:
                    why = f"({text or 'no annotation'})"
                pr = f" PR #{u.pr['number']}" if u and u.pr else ""
                print(f"- {d['repo']} {r['event']}{pr} `{r['head_branch']}` "
                      f"`{r['head_sha'][:8]}` {link(r, 'run')}: "
                      f"`{j['name']}` cancelled {how}, {why}.")
                rows += 1
    if not rows:
        print("None.")

    print("\n### Branch push runs after the change\n")
    rows = 0
    for d in data:
        for u in d["after_all"]:
            for r in u.push_runs:
                print(f"- {d['repo']} {link(r)} on `{r['head_branch']}` "
                      f"(`{r['head_sha'][:8]}`), matching an update")
                rows += 1
        for r in d["unmatched"]:
            if ts(r["created_at"]) >= d["boundary"]:
                print(f"- {d['repo']} {link(r)} on `{r['head_branch']}` "
                      f"(`{r['head_sha'][:8]}`)")
                rows += 1
    if not rows:
        print("None.")

    print("\n### Events after the change\n")
    print("| Repo | Event | Runs | Job names | Jobs never started "
          "(superseded / no runner / other) |")
    print("|---|---|---|---|---|")
    for d in data:
        seen = {}
        for r in d["later"]:
            ev = r["event"] + (f" `{r['head_branch']}`"
                               if r["event"] == "push" else "")
            seen.setdefault(ev, []).append(r)
        for ev, rs in sorted(seen.items()):
            names = sorted({j["name"] for r in rs for j in JOBS[r["id"]]})
            never = [cancel_reason(d["repo"], j)[0]
                     for r in rs for j in JOBS[r["id"]]
                     if j["status"] == "completed" and not acquired(j)]
            print(f"| {d['repo']} | {ev} | {len(rs)} | {', '.join(names)} | "
                  + " / ".join(str(never.count(k)) for k in
                               ("superseded", "no runner", "other")) + " |")


if __name__ == "__main__":
    main()
