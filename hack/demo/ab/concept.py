#!/usr/bin/env python3
"""Generate the two concept figures used in the README (standard library only).

    hack/demo/ab/concept.py docs/images

  concept-race.svg          "Node Ready ≠ workload ready": the race, before and after
  concept-architecture.svg  how NodeReadinessCheck / this controller / Node conditions /
                            node-readiness-controller / taints / scheduler fit together
"""
import sys
from html import escape as esc
from pathlib import Path

# GitHub light palette
FG, MUTED, LINE = "#24292f", "#57606a", "#d0d7de"
BLUE, BLUE_BG = "#0969da", "#ddf4ff"
GREEN, GREEN_BG = "#1a7f37", "#dafbe1"
RED, RED_BG = "#cf222e", "#ffebe9"
AMBER, AMBER_BG = "#9a6700", "#fff8c5"
PURPLE, PURPLE_BG = "#8250df", "#fbefff"
FONT = 'font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Helvetica,Arial,sans-serif"'
MONO = 'font-family="ui-monospace,SFMono-Regular,Menlo,monospace"'


class SVG:
    def __init__(self, w, h):
        self.w, self.h = w, h
        self.parts = [f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}" viewBox="0 0 {w} {h}" {FONT} font-size="13">',
                      '<defs>'
                      f'<marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse"><path d="M0 0L10 5L0 10z" fill="{MUTED}"/></marker>'
                      f'<marker id="arrow-green" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse"><path d="M0 0L10 5L0 10z" fill="{GREEN}"/></marker>'
                      f'<marker id="arrow-red" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse"><path d="M0 0L10 5L0 10z" fill="{RED}"/></marker>'
                      '</defs>',
                      f'<rect width="{w}" height="{h}" fill="#ffffff"/>']

    def rect(self, x, y, w, h, fill="#fff", stroke=LINE, rx=6, dash=None, sw=1):
        d = f' stroke-dasharray="{dash}"' if dash else ""
        self.parts.append(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="{rx}" fill="{fill}" stroke="{stroke}" stroke-width="{sw}"{d}/>')

    def text(self, x, y, s, size=13, fill=FG, weight="normal", anchor="start", mono=False, italic=False):
        f = MONO if mono else ""
        st = ' font-style="italic"' if italic else ""
        self.parts.append(f'<text x="{x}" y="{y}" font-size="{size}" fill="{fill}" font-weight="{weight}" text-anchor="{anchor}" {f}{st}>{esc(s)}</text>')

    def lines(self, x, y, items, size=12, fill=FG, lh=16, mono=False, anchor="start"):
        for i, s in enumerate(items):
            self.text(x, y + i * lh, s, size=size, fill=fill, mono=mono, anchor=anchor)

    def arrow(self, x1, y1, x2, y2, color=MUTED, dash=None, marker="arrow", sw=1.5):
        d = f' stroke-dasharray="{dash}"' if dash else ""
        self.parts.append(f'<path d="M{x1} {y1}L{x2} {y2}" stroke="{color}" stroke-width="{sw}" fill="none" marker-end="url(#{marker})"{d}/>')

    def path(self, d, color=MUTED, dash=None, marker="arrow", sw=1.5):
        dd = f' stroke-dasharray="{dash}"' if dash else ""
        m = f' marker-end="url(#{marker})"' if marker else ""
        self.parts.append(f'<path d="{d}" stroke="{color}" stroke-width="{sw}" fill="none"{m}{dd}/>')

    def pill(self, x, y, s, fill, color, w=None):
        w = w or (len(s) * 6.6 + 18)
        self.rect(x, y, w, 20, fill=fill, stroke=color, rx=10)
        self.text(x + w / 2, y + 14, s, size=11, fill=color, weight="bold", anchor="middle")
        return w

    def pods(self, x, y, n, color, fill, label=None):
        for i in range(n):
            self.rect(x + i * 16, y, 12, 12, fill=fill, stroke=color, rx=2)
        if label:
            self.text(x + n * 16 + 6, y + 10, label, size=11, fill=color)

    def write(self, path):
        self.parts.append("</svg>")
        Path(path).write_text("\n".join(self.parts))


# ------------------------------------------------------------------ figure 1: the race

def race_figure(out):
    W, H = 1000, 560
    s = SVG(W, H)
    s.text(24, 34, "Node Ready ≠ workload ready", size=20, weight="bold")
    s.text(24, 56, "kubelet reports Ready when the runtime and network are up — not when the CSI drivers and node agents your pods need are.", fill=MUTED)

    def panel(y0, title, title_color, gated):
        # frame
        s.rect(24, y0, W - 48, 220, fill="#f6f8fa", stroke=LINE, rx=10)
        s.text(40, y0 + 26, title, size=15, weight="bold", fill=title_color)
        # time axis
        ax_x0, ax_x1, ax_y = 230, W - 70, y0 + 196
        s.arrow(ax_x0, ax_y, ax_x1, ax_y, color=MUTED)
        t_join, t_dep = ax_x0 + 40, ax_x0 + 420      # node joins / dependency ready
        for tx, lab in ((t_join, "node joins, kubelet Ready=True"), (t_dep, "CSI driver registered · agent Ready")):
            s.path(f"M{tx} {y0+44}L{tx} {ax_y}", color=LINE, dash="3 3", marker=None)
            s.text(tx, ax_y + 16, lab, size=11, fill=MUTED, anchor="middle")
        s.text(ax_x1, ax_y + 16, "time", size=11, fill=MUTED, anchor="end")

        rows = [("kubelet", y0 + 62), ("scheduler → pods", y0 + 98), ("CSI driver / node agent", y0 + 134), ("startup taint", y0 + 170)]
        for name, ry in rows:
            s.text(216, ry + 5, name, size=12, fill=FG, anchor="end", weight="bold")

        # kubelet row: Ready bar
        s.rect(t_join, rows[0][1] - 8, ax_x1 - t_join - 20, 16, fill=GREEN_BG, stroke=GREEN, rx=4)
        s.text(t_join + 8, rows[0][1] + 4, "Ready=True", size=11, fill=GREEN, mono=True)

        # dependency row: starting (amber) then ready (green)
        s.rect(t_join, rows[2][1] - 8, t_dep - t_join, 16, fill=AMBER_BG, stroke=AMBER, rx=4)
        s.text(t_join + 8, rows[2][1] + 4, "starting… (image pull, registration, probes)", size=11, fill=AMBER)
        s.rect(t_dep, rows[2][1] - 8, ax_x1 - t_dep - 20, 16, fill=GREEN_BG, stroke=GREEN, rx=4)
        s.text(t_dep + 8, rows[2][1] + 4, "ready", size=11, fill=GREEN, mono=True)

        if not gated:
            # pods land at join
            s.pods(t_join + 4, rows[1][1] - 6, 10, RED, RED_BG, "bound immediately")
            # race window
            s.rect(t_join, y0 + 44, t_dep - t_join, 108, fill=RED_BG, stroke=RED, dash="4 3", rx=4)
            s.text((t_join + t_dep) / 2, y0 + 58 + 2, "race window", size=12, fill=RED, weight="bold", anchor="middle")
            s.lines(t_dep + 10, y0 + 56, ["pods are on the node but the dependency is not:",
                                          "• FailedMount: driver not registered (retry loop, events, alarms)",
                                          "• application runs before the security / monitoring agent sees it"],
                    size=11, fill=RED, lh=14)
            # taint row: none
            s.text(t_join + 8, rows[3][1] + 4, "none", size=11, fill=MUTED, mono=True, italic=True)
        else:
            # taint from join until dependency ready
            s.rect(t_join, rows[3][1] - 8, t_dep - t_join, 16, fill=BLUE_BG, stroke=BLUE, rx=4)
            s.text(t_join + 8, rows[3][1] + 4, "node.example/not-ready:NoSchedule", size=11, fill=BLUE, mono=True)
            # controller removes it
            s.text(t_dep + 8, rows[3][1] + 4, "removed by node-readiness-provider → scheduler may bind", size=11, fill=GREEN)
            # pods held, then bound
            s.pods(t_join + 4, rows[1][1] - 6, 10, MUTED, "#fff", "Pending (taint not tolerated)")
            s.pods(t_dep + 4, rows[1][1] - 6, 10, GREEN, GREEN_BG, "bound once the dependency is ready")
            # condition annotation
            s.path(f"M{t_dep} {rows[2][1]+8}L{t_dep} {rows[3][1]-8}", color=GREEN, marker="arrow-green")
            s.text(t_dep - 6, rows[2][1] + 30, "condition True", size=11, fill=GREEN, anchor="end", mono=True)
            # DaemonSet tolerates the taint
            s.text(t_join + 8, rows[2][1] - 14, "DaemonSet pods tolerate the taint, so they start on the new node", size=10, fill=MUTED, italic=True)

    race_y = 78
    panel(race_y, "BEFORE  —  Node Ready is the only gate", RED, gated=False)
    panel(race_y + 240, "AFTER  —  startup taint + node-readiness-provider", GREEN, gated=True)
    s.text(24, H - 14, "Measured on kind (hack/demo/ab): 40–50 FailedMount events / 227 unobserved pod-seconds before · 0 / 0 after.", size=11, fill=MUTED)
    s.write(out)


# ------------------------------------------------------------------ figure 2: architecture

def architecture_figure(out):
    W, H = 1000, 520
    s = SVG(W, H)
    s.text(24, 34, "How the pieces fit", size=20, weight="bold")
    s.text(24, 56, "This project turns facts on the node into Node conditions. kubernetes-sigs/node-readiness-controller turns conditions into scheduling gates.", fill=MUTED)

    # column x positions
    cx = [24, 250, 520, 770]
    cw = [190, 230, 210, 206]
    top = 90

    # ---- column 1: facts
    s.text(cx[0], top, "facts on the node", size=12, fill=MUTED, weight="bold")
    s.rect(cx[0], top + 12, cw[0], 62, fill="#fff")
    s.lines(cx[0] + 12, top + 34, ["CSINode", "  spec.drivers[]"], mono=True, size=12)
    s.text(cx[0] + 12, top + 66, "did the CSI driver register with kubelet?", size=10, fill=MUTED)
    s.rect(cx[0], top + 90, cw[0], 62, fill="#fff")
    s.lines(cx[0] + 12, top + 112, ["Pod (owned by DaemonSet)", "  status.conditions Ready"], mono=True, size=12)
    s.text(cx[0] + 12, top + 144, "is the agent on this node Ready?", size=10, fill=MUTED)

    # ---- column 2: this project
    s.rect(cx[1] - 10, top - 20, cw[1] + 20, 300, fill=BLUE_BG, stroke=BLUE, rx=10, dash="5 4")
    s.text(cx[1], top, "this project", size=12, fill=BLUE, weight="bold")
    s.rect(cx[1], top + 12, cw[1], 96, fill="#fff", stroke=BLUE)
    s.text(cx[1] + 12, top + 32, "NodeReadinessCheck (CRD)", size=12, weight="bold", fill=BLUE)
    s.lines(cx[1] + 12, top + 52, ["conditionType: example/CSIReady",
                                   "csiDriver: {name: secrets-store.csi.k8s.io}",
                                   "nodeSelector: {workload: app}"], mono=True, size=10.5, lh=14)
    s.text(cx[1] + 12, top + 100, "“what to watch, which condition to write”", size=10, fill=MUTED, italic=True)
    s.rect(cx[1], top + 130, cw[1], 70, fill="#fff", stroke=BLUE)
    s.text(cx[1] + 12, top + 150, "node-readiness-provider", size=12, weight="bold", fill=BLUE)
    s.lines(cx[1] + 12, top + 168, ["watches CSINode / DaemonSet pods per node,",
                                    "writes one condition per check to nodes/status"], size=10.5, fill=FG, lh=14)
    s.rect(cx[1], top + 222, cw[1], 46, fill="#fff", stroke=BLUE)
    s.text(cx[1] + 12, top + 240, "standalone mode (optional)", size=11, weight="bold", fill=BLUE)
    s.text(cx[1] + 12, top + 256, "removeTaint: remove the startup taint itself", size=10.5, fill=FG)

    # ---- column 3: the Node
    s.text(cx[2], top, "Node object", size=12, fill=MUTED, weight="bold")
    s.rect(cx[2], top + 12, cw[2], 180, fill="#fff")
    s.text(cx[2] + 12, top + 32, "status.conditions", size=12, mono=True, weight="bold")
    s.lines(cx[2] + 12, top + 52, ["- type: Ready            # kubelet",
                                   "  status: \"True\""], mono=True, size=10.5, lh=14)
    s.rect(cx[2] + 8, top + 86, cw[2] - 16, 46, fill=GREEN_BG, stroke=GREEN, rx=4)
    s.lines(cx[2] + 14, top + 104, ["- type: example/CSIReady # this project",
                                    "  status: \"True\"  reason: CSIDriverRegistered"], mono=True, size=10.5, lh=14, fill=GREEN)
    s.text(cx[2] + 12, top + 152, "spec.taints", size=12, mono=True, weight="bold")
    s.rect(cx[2] + 8, top + 160, cw[2] - 16, 24, fill=AMBER_BG, stroke=AMBER, rx=4)
    s.text(cx[2] + 14, top + 176, "example/not-ready:NoSchedule  (startup taint)", mono=True, size=10.5, fill=AMBER)

    # ---- column 4: upstream + scheduler
    s.rect(cx[3] - 10, top - 20, cw[3] + 20, 300, fill=PURPLE_BG, stroke=PURPLE, rx=10, dash="5 4")
    s.text(cx[3], top, "kubernetes-sigs/node-readiness-controller", size=11, fill=PURPLE, weight="bold")
    s.rect(cx[3], top + 12, cw[3], 96, fill="#fff", stroke=PURPLE)
    s.text(cx[3] + 12, top + 32, "NodeReadinessRule (CRD)", size=12, weight="bold", fill=PURPLE)
    s.lines(cx[3] + 12, top + 52, ["conditions:", "- type: example/CSIReady", "  requiredStatus: \"True\"", "taint: example/not-ready"], mono=True, size=10.5, lh=14)
    s.rect(cx[3], top + 130, cw[3], 70, fill="#fff", stroke=PURPLE)
    s.text(cx[3] + 12, top + 150, "NRC controller", size=12, weight="bold", fill=PURPLE)
    s.lines(cx[3] + 12, top + 168, ["keeps the taint while any required",
                                    "condition is not True; removes it after"], size=10.5, lh=14)
    s.rect(cx[3], top + 222, cw[3], 46, fill="#fff")
    s.text(cx[3] + 12, top + 240, "kube-scheduler", size=12, weight="bold")
    s.text(cx[3] + 12, top + 256, "binds pods only to nodes without the taint", size=10.5)

    # ---- arrows
    # facts -> provider
    s.arrow(cx[0] + cw[0], top + 43, cx[1], top + 160, color=BLUE)
    s.arrow(cx[0] + cw[0], top + 121, cx[1], top + 170, color=BLUE)
    # check -> provider
    s.arrow(cx[1] + cw[1] / 2, top + 108, cx[1] + cw[1] / 2, top + 130, color=BLUE)
    # provider -> node condition
    s.arrow(cx[1] + cw[1], top + 165, cx[2] + 8, top + 109, color=GREEN, marker="arrow-green")
    s.text(cx[1] + cw[1] + 6, top + 128, "patch nodes/status", size=10, fill=GREEN, mono=True)
    # node condition -> NRC
    s.arrow(cx[2] + cw[2], top + 109, cx[3], top + 165, color=PURPLE)
    s.text(cx[2] + cw[2] + 4, top + 128, "watch", size=10, fill=PURPLE, mono=True)
    # NRC -> taint
    s.path(f"M{cx[3]} {top+185}C{cx[3]-60} {top+185},{cx[2]+cw[2]+30} {top+172},{cx[2]+cw[2]} {top+172}", color=PURPLE)
    s.text(cx[2] + cw[2] + 4, top + 200, "add / remove taint", size=10, fill=PURPLE, mono=True)
    # taint -> scheduler
    s.path(f"M{cx[2]+cw[2]/2} {top+192}L{cx[2]+cw[2]/2} {top+245}L{cx[3]} {top+245}", color=MUTED)
    # standalone dashed
    s.path(f"M{cx[1]+cw[1]} {top+245}C{cx[1]+cw[1]+40} {top+245},{cx[2]-40} {top+180},{cx[2]+8} {top+180}", color=BLUE, dash="4 3")
    s.text(cx[1] + cw[1] + 10, top + 262, "no NRC installed: remove the taint directly", size=10, fill=BLUE, italic=True)

    # ---- bottom: scenario pills
    y = top + 310
    s.text(24, y + 14, "Signals the provider can emit today", size=12, weight="bold")
    x = 24
    for lab, c, bg in (("CSI driver registered (CSINode)", GREEN, GREEN_BG), ("DaemonSet pod Ready on the node", GREEN, GREEN_BG)):
        x += s.pill(x, y + 24, lab, bg, c) + 10
    s.text(24, y + 70, "Who removes the startup taint", size=12, weight="bold")
    s.lines(24, y + 90, ["• with node-readiness-controller: the NodeReadinessRule does, using the condition (recommended)",
                         "• without it: set removeTaint on the NodeReadinessCheck and this controller removes it once (never re-adds)"],
            size=11, fill=FG, lh=16)
    s.write(out)


# ------------------------------------------------------------------ figure 3: the story, for everyone

TEXT = {
    "en": {
        "title": "A new node is like a new store: the lights are on, but is it ready for customers?",
        "sub": "Kubernetes marks a node “Ready” when the basics work. The storage driver and the security agent that your apps need may still be setting up.",
        "left": "WITHOUT a gate (today)", "right": "WITH node-readiness-provider",
        "ready": "READY", "preparing": "PREPARING", "open": "OPEN",
        "storage": "storage driver", "agent": "security agent",
        "setting_up": "setting up…", "ok": "ready",
        "l1": ["1. A new node joins.", "kubelet turns the READY light on."],
        "l2": ["2. The scheduler sends the apps in", "right away — but the storage driver", "and the agent are not there yet."],
        "l3": ["3. Apps fail to mount their secrets", "(FailedMount ×50) and run with", "nobody watching them (227 s)."],
        "r1": ["1. The node joins with a", "“PREPARING” sign (a startup taint).", "Only setup DaemonSets may enter."],
        "r2": ["2. node-readiness-provider checks the", "node and writes the answer on it:", "☑ storage driver   ☑ agent Ready"],
        "r3": ["3. Sign comes down → apps enter.", "Everything they need is already", "there. 0 failures, 0 unobserved."],
        "pods_wait": "apps wait outside (Pending)", "pods_in": "apps enter",
        "measured": "Numbers are from a real run on kind (hack/demo/ab).",
    },
    "ja": {
        "title": "新しい Node は「開店準備中の店」— 電気は点いたけど、お客さんを入れていい？",
        "sub": "Kubernetes は基本機能が動けば Node を「Ready」にします。アプリが必要とするストレージドライバや監視・セキュリティ Agent は、まだ準備中かもしれません。",
        "left": "ゲートなし（今のまま）", "right": "node-readiness-provider あり",
        "ready": "READY", "preparing": "準備中", "open": "OPEN",
        "storage": "ストレージドライバ", "agent": "セキュリティ Agent",
        "setting_up": "準備中…", "ok": "準備完了",
        "l1": ["1. 新しい Node が参加。", "kubelet が READY ランプを点ける。"],
        "l2": ["2. scheduler はすぐアプリを送り込む。", "でもストレージドライバと Agent は", "まだ来ていない。"],
        "l3": ["3. アプリは Secret をマウントできず", "(FailedMount ×50)、誰にも監視されずに", "動いてしまう (227 秒)。"],
        "r1": ["1. Node は「準備中」の札", "(startup taint) を掲げて参加。", "準備用の DaemonSet だけ入れる。"],
        "r2": ["2. node-readiness-provider が Node を", "点検し、結果を Node 自身に書く:", "☑ ストレージドライバ ☑ Agent Ready"],
        "r3": ["3. 札が外れてアプリが入店。", "必要なものはもう揃っている。", "失敗 0、未監視 0。"],
        "pods_wait": "アプリは外で待つ (Pending)", "pods_in": "アプリが入る",
        "measured": "数字は kind 上の実測 (hack/demo/ab)。",
    },
}


def story_figure(out, lang="en"):
    T = TEXT[lang]
    W, H = 1120, 720
    NW = 232  # node box width
    s = SVG(W, H)
    s.text(24, 34, T["title"], size=19, weight="bold")
    s.text(24, 56, T["sub"], size=12, fill=MUTED)

    def node(x, y, w, h, lamp, lamp_color, lamp_bg, storage_ok, agent_ok, sign=None, sign_color=None, sign_bg=None):
        # the "store"
        s.rect(x, y, w, h, fill="#fff", stroke=FG, rx=8, sw=1.5)
        s.rect(x, y, w, 22, fill="#f6f8fa", stroke=FG, rx=8, sw=1.5)
        s.text(x + 10, y + 16, "node", size=11, fill=MUTED, weight="bold")
        # lamp
        s.parts.append(f'<circle cx="{x+w-16}" cy="{y+11}" r="6" fill="{lamp_color}"/>')
        s.text(x + w - 26, y + 16, lamp, size=10, fill=lamp_color, weight="bold", anchor="end")
        # two shelves inside
        for i, (label, ok) in enumerate(((T["storage"], storage_ok), (T["agent"], agent_ok))):
            sy = y + 34 + i * 30
            fill, stroke, status = (GREEN_BG, GREEN, T["ok"]) if ok else (AMBER_BG, AMBER, T["setting_up"])
            s.rect(x + 10, sy, w - 20, 24, fill=fill, stroke=stroke, rx=4)
            s.text(x + 18, sy + 16, label, size=10.5, fill=FG)
            s.text(x + w - 18, sy + 16, ("✔ " if ok else "⌛ ") + status, size=10.5, fill=stroke, anchor="end", weight="bold")
        # sign on the door
        if sign:
            s.rect(x + w / 2 - 44, y + h - 4, 88, 22, fill=sign_bg, stroke=sign_color, rx=4, sw=1.5)
            s.text(x + w / 2, y + h + 12, sign, size=11, fill=sign_color, weight="bold", anchor="middle")

    def apps(x, y, n, color, fill, dx=14):
        for i in range(n):
            s.rect(x + i * dx, y, 11, 11, fill=fill, stroke=color, rx=2)

    def column(x0, header, hcolor, hbg, steps):
        s.rect(x0, 78, 528, H - 110, fill="#fafbfc", stroke=LINE, rx=12)
        s.rect(x0, 78, 528, 34, fill=hbg, stroke=hbg, rx=12)
        s.text(x0 + 264, 101, header, size=15, fill=hcolor, weight="bold", anchor="middle")
        y = 130
        for draw, text in steps:
            draw(x0 + 16, y)
            s.lines(x0 + 16 + NW + 22, y + 22, text, size=12.5, fill=FG, lh=19)
            y += 180

    # ----- left column (no gate)
    def l1(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, False, False)

    def l2(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, False, False)
        apps(x + 46, y + 118, 10, RED, RED_BG)
        for i in range(3):
            s.arrow(x + 66 + i * 50, y + 116, x + 66 + i * 50, y + 104, color=RED, marker="arrow-red")

    def l3(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, True, True)
        apps(x + 46, y + 118, 10, RED, RED_BG)
        s.text(x + NW / 2, y + 150, "✘  FailedMount ×50", size=13, fill=RED, weight="bold", anchor="middle")

    # ----- right column (gate)
    def r1(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, False, False, sign=T["preparing"], sign_color=AMBER, sign_bg=AMBER_BG)
        apps(x + 46, y + 134, 10, MUTED, "#fff")
        s.text(x + NW / 2, y + 160, T["pods_wait"], size=10.5, fill=MUTED, anchor="middle")

    def r2(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, True, True, sign=T["preparing"], sign_color=AMBER, sign_bg=AMBER_BG)
        apps(x + 46, y + 134, 10, MUTED, "#fff")
        # the controller "inspector" badge, beside the node, pointing into it
        s.rect(x + NW - 70, y - 26, 96, 24, fill=BLUE_BG, stroke=BLUE, rx=12)
        s.text(x + NW - 22, y - 10, "provider ✔✔", size=11, fill=BLUE, weight="bold", anchor="middle")
        s.arrow(x + NW - 40, y - 2, x + NW - 40, y + 30, color=BLUE)

    def r3(x, y):
        node(x, y, NW, 100, T["ready"], GREEN, GREEN_BG, True, True, sign=T["open"], sign_color=GREEN, sign_bg=GREEN_BG)
        apps(x + 46, y + 140, 10, GREEN, GREEN_BG)
        for i in range(3):
            s.arrow(x + 66 + i * 50, y + 138, x + 66 + i * 50, y + 124, color=GREEN, marker="arrow-green")
        s.text(x + NW / 2, y + 170, "✔  0", size=13, fill=GREEN, weight="bold", anchor="middle")

    column(24, T["left"], RED, RED_BG, [(l1, T["l1"]), (l2, T["l2"]), (l3, T["l3"])])
    column(568, T["right"], GREEN, GREEN_BG, [(r1, T["r1"]), (r2, T["r2"]), (r3, T["r3"])])
    s.text(24, H - 12, T["measured"], size=11, fill=MUTED)
    s.write(out)


if __name__ == "__main__":
    outdir = Path(sys.argv[1] if len(sys.argv) > 1 else "docs/images")
    outdir.mkdir(parents=True, exist_ok=True)
    race_figure(outdir / "concept-race.svg")
    architecture_figure(outdir / "concept-architecture.svg")
    story_figure(outdir / "story.svg", "en")
    story_figure(outdir / "story-ja.svg", "ja")
    print("wrote concept-race.svg concept-architecture.svg story.svg story-ja.svg in", outdir)
