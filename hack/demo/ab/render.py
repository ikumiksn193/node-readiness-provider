#!/usr/bin/env python3
"""Render the A/B artifacts into SVGs for the README.

    hack/demo/ab/render.py /tmp/nrp-ab docs/images

Produces, per scenario pair (csi, ds):
  <name>-timeline.svg   static before/after timeline (pods vs. dependency)
  <name>-replay.svg     animated "kubectl get pods -w"-style replay, before
                        and after side by side, driven by the real event
                        timestamps. GitHub renders animated SVG in README.

Standard library only; no matplotlib.
"""
import json
import sys
from datetime import datetime, timezone
from html import escape
from pathlib import Path


def ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()


def load(base, name):
    d = Path(base) / name
    if not d.exists():
        return None
    ev = json.loads((d / "events.json").read_text())["items"]
    pods = json.loads((d / "pods.json").read_text())["items"]
    tl = (d / "timeline.log").read_text().splitlines()
    return {"events": ev, "pods": pods, "timeline": tl, "dir": d}


def event_time(e):
    return e.get("eventTime") or e.get("firstTimestamp") or e.get("lastTimestamp")


def applied_at(tl):
    for line in tl:
        if " applied at " in line:
            hhmmss = line.split(" applied at ")[1].strip()
            # date is in the ISO timestamps elsewhere; reuse today's date from events
            return hhmmss
    return None


def scenario_facts(run, kind):
    """Extract per-pod timings and the dependency-ready moment, in seconds
    relative to the moment the workload was applied."""
    ev = run["events"]
    sched = {}
    for e in ev:
        n = e["involvedObject"]["name"]
        if e["reason"] == "Scheduled" and n.startswith("app-"):
            sched[n] = ts(event_time(e))
    if not sched:
        return None
    t0 = None
    # 'applied at HH:MM:SS' in the timeline; anchor on the date of the first event
    for line in run["timeline"]:
        if " applied at " in line:
            hhmmss = line.split(" applied at ")[1].strip()
            any_ts = event_time(ev[0])
            day = any_ts[:10]
            t0 = ts(f"{day}T{hhmmss}Z")
    if t0 is None:
        t0 = min(sched.values())

    if kind == "csi":
        # dependency ready = first moment the controller/driver registered;
        # before-scenario: use the "driver registered in CSINode at" line.
        dep = None
        for line in run["timeline"]:
            if "driver registered in CSINode at" in line:
                hhmmss = line.split(" at ")[1].split(" ")[0]
                dep = ts(f"{event_time(ev[0])[:10]}T{hhmmss}Z")
        race = [e for e in ev if e["reason"] == "FailedMount"
                and "not found in the list of registered CSI drivers" in e.get("message", "")]
        race_count = sum(e.get("count") or 1 for e in race)
        race_pods = len({e["involvedObject"]["name"] for e in race})
        bad_count = race_count
        dep_label = "CSI driver registered"
        bad_label = f"{race_count} FailedMount (driver not registered) on {race_pods}/10 pods"
    else:
        agent = json.loads((run["dir"] / "agent.json").read_text())["items"]
        dep = None
        for a in agent:
            if a["spec"].get("nodeName", "").endswith("-worker"):
                for c in a["status"].get("conditions", []):
                    if c["type"] == "Ready" and c["status"] == "True":
                        dep = ts(c["lastTransitionTime"])
        dep_label = "node-agent Ready"
        unobserved = 0
        n_bad = 0
        bad_count = 0
        for p in run["pods"]:
            cs = p["status"].get("containerStatuses") or []
            st = cs and cs[0].get("state", {}).get("running", {}).get("startedAt")
            if st and dep:
                w = max(dep - ts(st), 0)
                unobserved += w
                n_bad += 1 if w > 0 else 0
        bad_count = n_bad
        bad_label = f"{n_bad}/10 pods ran unobserved, {int(unobserved)} pod-seconds total"

    pods = sorted(sched.items(), key=lambda kv: kv[1])
    return {
        "t0": t0, "dep": dep, "dep_label": dep_label, "bad_label": bad_label,
        "pods": [(n, t - t0) for n, t in pods],
        "dep_rel": (dep - t0) if dep else None,
        "bad": bad_count > 0,
    }


# ---------------------------------------------------------------- static timeline

def timeline_svg(before, after, title, out):
    W, H = 900, 340
    left, right = 190, 40
    span = max(30, (max(before["dep_rel"] or 0, after["dep_rel"] or 0,
                        max(t for _, t in before["pods"]), max(t for _, t in after["pods"])) + 5))
    def x(t):
        return left + (W - left - right) * t / span

    rows = []
    rows.append(f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" font-family="ui-monospace,Menlo,monospace" font-size="13">')
    rows.append(f'<rect width="{W}" height="{H}" fill="#0d1117"/>')
    rows.append(f'<text x="20" y="28" fill="#e6edf3" font-size="16" font-weight="bold">{escape(title)}</text>')
    rows.append(f'<text x="20" y="48" fill="#8b949e">seconds after the workload was applied →</text>')
    # axis
    for s in range(0, int(span) + 1, 5):
        rows.append(f'<line x1="{x(s):.1f}" y1="60" x2="{x(s):.1f}" y2="{H-30}" stroke="#30363d"/>')
        rows.append(f'<text x="{x(s):.1f}" y="{H-14}" fill="#8b949e" text-anchor="middle">{s}</text>')

    def lane(y, label, run, color):
        rows.append(f'<text x="20" y="{y+5}" fill="#e6edf3" font-weight="bold">{escape(label)}</text>')
        # dependency marker
        if run["dep_rel"] is not None:
            dx = x(run["dep_rel"])
            rows.append(f'<line x1="{dx:.1f}" y1="{y-28}" x2="{dx:.1f}" y2="{y+34}" stroke="#3fb950" stroke-width="2" stroke-dasharray="4 3"/>')
            rows.append(f'<text x="{dx+4:.1f}" y="{y-18}" fill="#3fb950">{escape(run["dep_label"])} (+{run["dep_rel"]:.0f}s)</text>')
        # pods
        for i, (_, t) in enumerate(run["pods"]):
            px = x(t)
            py = y - 10 + (i % 5) * 5
            bad = run["dep_rel"] is not None and t < run["dep_rel"]
            fill = "#f85149" if bad else color
            rows.append(f'<circle cx="{px:.1f}" cy="{py}" r="4" fill="{fill}"/>')
        first = min(t for _, t in run["pods"])
        rows.append(f'<text x="{x(first)+8:.1f}" y="{y+30}" fill="#c9d1d9">10 pods scheduled at +{first:.0f}s</text>')
        rows.append(f'<text x="{W-right}" y="{y+48}" fill="{"#f85149" if run["bad"] else "#3fb950"}" font-size="12" text-anchor="end">{"✘" if run["bad"] else "✔"} {escape(run["bad_label"])}</text>')

    lane(115, "before (no gate)", before, "#58a6ff")
    lane(245, "after (gate)", after, "#58a6ff")
    rows.append(f'<text x="{W-right}" y="{H-14}" fill="#8b949e" text-anchor="end" font-size="11">● pod scheduled   ● red = scheduled before the dependency was ready</text>')
    rows.append("</svg>")
    Path(out).write_text("\n".join(rows))


# ---------------------------------------------------------------- animated replay

def replay_svg(before, after, title, out, seconds_per_second=0.5):
    """Side-by-side terminal-style replay. Real elapsed seconds are scaled by
    seconds_per_second for the animation; a loop restarts every cycle."""
    W, H = 960, 420
    col_w = (W - 60) // 2
    span = max((before["dep_rel"] or 0), (after["dep_rel"] or 0),
               max(t for _, t in before["pods"]), max(t for _, t in after["pods"])) + 4
    dur = span * seconds_per_second + 2.5  # animation cycle length

    def at(t):  # animation time for real relative second t
        return 0.5 + t * seconds_per_second

    rows = [f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" font-family="ui-monospace,Menlo,monospace" font-size="12">',
            f'<rect width="{W}" height="{H}" rx="8" fill="#0d1117"/>',
            f'<text x="20" y="26" fill="#e6edf3" font-size="15" font-weight="bold">{escape(title)}</text>',
            f'<text x="{W-20}" y="26" fill="#8b949e" text-anchor="end">replay, 1 real second = {seconds_per_second}s</text>']

    def column(x0, label, run):
        rows.append(f'<text x="{x0}" y="56" fill="#8b949e">$ kubectl get pods -w   <tspan fill="#e6edf3" font-weight="bold">[{escape(label)}]</tspan></text>')
        y = 80
        # clock
        rows.append(f'<text x="{x0}" y="{y}" fill="#8b949e">t = <tspan fill="#e6edf3">+0s</tspan> after apply</text>')
        for s in range(1, int(span) + 1):
            rows.append(f'<text x="{x0+30}" y="{y}" fill="#e6edf3" opacity="0">+{s}s'
                        f'<set attributeName="opacity" to="1" begin="{at(s):.2f}s" dur="{seconds_per_second:.2f}s" fill="remove" repeatCount="indefinite"/>'
                        f'</text>')
        y += 24
        # dependency line
        dep = run["dep_rel"]
        if dep is not None:
            rows.append(f'<text x="{x0}" y="{y}" fill="#3fb950" opacity="0">✔ {escape(run["dep_label"])}  (+{dep:.0f}s)'
                        f'<set attributeName="opacity" to="1" begin="{at(dep):.2f}s" end="{dur:.2f}s" repeatCount="indefinite"/></text>')
        y += 22
        # pods
        for i, (name, t) in enumerate(run["pods"]):
            bad = dep is not None and t < dep
            color = "#f85149" if bad else "#58a6ff"
            status = "ContainerCreating → FailedMount ✘" if (bad and "FailedMount" in run["bad_label"]) else \
                     ("Running (agent not Ready yet) ✘" if bad else "Running ✔")
            short = name[:22]
            rows.append(f'<text x="{x0}" y="{y}" fill="#8b949e" opacity="0.5">{escape(short):<24} Pending'
                        f'<set attributeName="opacity" to="0" begin="{at(t):.2f}s" end="{dur:.2f}s" repeatCount="indefinite"/></text>')
            rows.append(f'<text x="{x0}" y="{y}" fill="{color}" opacity="0">{escape(short):<24} {escape(status)}  (+{t:.0f}s)'
                        f'<set attributeName="opacity" to="1" begin="{at(t):.2f}s" end="{dur:.2f}s" repeatCount="indefinite"/></text>')
            y += 18
        y += 14
        col = "#f85149" if run["bad"] else "#3fb950"
        rows.append(f'<text x="{x0}" y="{y}" fill="{col}" font-weight="bold" opacity="0">{escape(run["bad_label"])}'
                    f'<set attributeName="opacity" to="1" begin="{at(span-1):.2f}s" end="{dur:.2f}s" repeatCount="indefinite"/></text>')

    column(20, "before: no gate", before)
    rows.append(f'<line x1="{W//2}" y1="44" x2="{W//2}" y2="{H-20}" stroke="#30363d"/>')
    column(W // 2 + 20, "after: startup taint + node-readiness-provider", after)
    # restart marker so the whole thing loops cleanly
    rows.append(f'<rect width="{W}" height="{H}" fill="#0d1117" opacity="0">'
                f'<animate attributeName="opacity" values="0;0;1;0" keyTimes="0;0.98;0.99;1" dur="{dur:.2f}s" repeatCount="indefinite"/></rect>')
    rows.append("</svg>")
    Path(out).write_text("\n".join(rows))


def main():
    base, outdir = sys.argv[1], sys.argv[2]
    Path(outdir).mkdir(parents=True, exist_ok=True)
    specs = [
        ("csi", "Node Ready ≠ CSI driver ready: pods vs. secrets-store.csi.k8s.io registration"),
        ("ds", "Node Ready ≠ agent ready: application pods vs. node-agent DaemonSet Ready"),
    ]
    for name, title in specs:
        b, a = load(base, f"{name}-before"), load(base, f"{name}-after")
        if not (b and a):
            print(f"skip {name}: missing artifacts", file=sys.stderr)
            continue
        fb, fa = scenario_facts(b, name), scenario_facts(a, name)
        timeline_svg(fb, fa, title, f"{outdir}/ab-{name}-timeline.svg")
        replay_svg(fb, fa, title, f"{outdir}/ab-{name}-replay.svg")
        print(f"wrote {outdir}/ab-{name}-timeline.svg and ab-{name}-replay.svg")
        print(f"  before: {fb['bad_label']}; after: {fa['bad_label']}")


if __name__ == "__main__":
    main()
