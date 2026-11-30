"""Checks of the static prototype, with Chromium through Playwright.

Run it from this folder:

    uv run --project ~/git/uipass --frozen python check_prototype.py

Options: --shots DIR saves screenshots there (keep DIR outside the repository);
--json FILE writes the measured results. The exit code is 0 only when every
check passes. Nothing is fetched from a network: the page is opened by file://.
"""
import argparse
import json
import pathlib
import re
import sys

from playwright.sync_api import sync_playwright

HERE = pathlib.Path(__file__).resolve().parent
URL = (HERE / "index.html").as_uri()
STATES = ["normal", "empty", "stale", "degraded", "hundred", "none"]
VIEWPORTS = [(1280, 800), (390, 844), (320, 568)]
SHELL = re.compile(r"(^|\s)(\$ |sudo |git |cairn |herdr |curl |npm |systemctl )|\s--[a-z][a-z-]+")
fails, results = [], {"screens": [], "contrast": [], "checks": {}}


def check(name, ok, detail=""):
    results["checks"].setdefault(name, {"pass": 0, "fail": 0})
    results["checks"][name]["pass" if ok else "fail"] += 1
    if not ok:
        fails.append(f"{name}: {detail}")


# ---------- contrast, computed from the colour tokens of styles.css ----------
def lum(hexa):
    v = [int(hexa[i:i + 2], 16) / 255 for i in (1, 3, 5)]
    v = [c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4 for c in v]
    return 0.2126 * v[0] + 0.7152 * v[1] + 0.0722 * v[2]


def ratio(a, b):
    la, lb = sorted([lum(a), lum(b)], reverse=True)
    return (la + 0.05) / (lb + 0.05)


def tokens(block):
    return dict(re.findall(r"--([a-z0-9-]+):\s*(#[0-9a-fA-F]{6})", block))


def contrast():
    css = (HERE / "styles.css").read_text(encoding="utf-8")
    light = tokens(css[css.index(":root {"):css.index("@media (prefers-color-scheme: dark)")])
    dark = dict(light)
    dark.update(tokens(css[css.index(':root[data-theme="dark"]'):css.index("* { box-sizing")]))
    text = [("ink", "bg"), ("ink", "surface"), ("ink-2", "bg"), ("ink-2", "surface"), ("ink-3", "bg"), ("ink-3", "surface"),
            ("amber", "bg"), ("amber", "surface"), ("amber", "amber-bg"), ("red", "bg"), ("red", "surface"), ("red", "red-bg"),
            ("ink", "amber-bg"), ("ink", "red-bg"), ("ink-2", "sunken"), ("bg", "ink"), ("strip-ink", "strip"), ("strip-amber", "strip")]
    shape = [("rule-2", "bg"), ("rule-2", "surface"), ("ink-3", "sunken"), ("amber-fill", "bg"), ("amber-fill", "surface"), ("amber-fill", "amber-bg"),
             ("red-fill", "bg"), ("red-fill", "surface"), ("red-fill", "red-bg"), ("focus", "bg"), ("focus", "surface"),
             ("strip-focus", "strip"), ("ink-3", "bg"), ("ink-2", "bg"), ("ink", "bg")]
    for theme, tk in (("light", light), ("dark", dark)):
        for kind, pairs, need in (("text", text, 4.5), ("outline", shape, 3.0)):
            for a, b in pairs:
                r = ratio(tk[a], tk[b])
                results["contrast"].append({"theme": theme, "kind": kind, "pair": f"{a} on {b}", "ratio": round(r, 2), "need": need})
                check("contrast", r >= need, f"{theme} {kind} {a} on {b}: {r:.2f} < {need}")
        r = ratio("#1a1200", tk["strip-amber"])
        results["contrast"].append({"theme": theme, "kind": "text", "pair": "badge text on strip-amber", "ratio": round(r, 2), "need": 4.5})
        check("contrast", r >= 4.5, f"{theme} badge {r:.2f}")


# ---------- the page ----------
def screens_of(page):
    return page.evaluate("""() => { const d = SFUdata(); const out = ['plant', 'needs', 'capacity', 'shift', 'log'];
      if (d.lines.length) { out.push('line-' + d.lines[0].id); out.push('line-' + d.lines[0].name); }
      if (d.lines.length > 3) { out.push('line-' + d.lines[3].id); }
      if (d.stations.length) { out.push('station-' + d.stations[0].id); out.push('station-' + d.stations[d.stations.length - 1].id); }
      if (d.needs.length) { out.push('needs-' + d.needs[0].id); }
      return out; }""")


def goto(page, frag):
    page.evaluate("f => { location.hash = '#' + f; }", frag)
    page.wait_for_function("f => location.hash === '#' + f || decodeURIComponent(location.hash) === '#' + f", arg=frag)
    settle(page)


def settle(page):
    page.evaluate("() => new Promise(r => setTimeout(r, 25))")


def close_dialog(page):
    if page.evaluate("() => !document.getElementById('sheet').hidden"):
        page.keyboard.press("Escape")


def measure(page, state, vp, frag, shots):
    w, h = vp
    m = page.evaluate("""() => {
      const de = document.documentElement, vw = innerWidth, wide = [];
      for (const e of document.querySelectorAll('body *')) {
        if (e.closest('[hidden]') || !e.getClientRects().length) continue;
        const r = e.getBoundingClientRect();
        if (r.width && (r.right > vw + 1 || r.left < -1) && !e.classList.contains('skip')) wide.push(e.tagName + '.' + e.className);
      }
      const marks = document.querySelectorAll('.mk');
      return { scrollWidth: de.scrollWidth, vw, wide: wide.slice(0, 5), height: de.scrollHeight,
        elements: document.querySelectorAll('#main *').length,
        stops: document.querySelectorAll('#main a[href], #main button, #main summary, #main [tabindex="0"], #main select, #main textarea').length,
        marks: marks.length,
        markStops: document.querySelectorAll('a.mk, .mk[tabindex], .mk[href], .marks a, .marks button, .marks [tabindex], .mk[role], .marks[role]').length,
        h1: document.querySelectorAll('#main h1').length, h2: document.querySelectorAll('#main h2').length,
        census: de.getAttribute('data-census'), c: window.SFUcensus,
        live: [...document.querySelectorAll('[aria-live], [role=status], [role=alert], [role=log]')].filter(e => !e.hidden && e.offsetParent !== null).length,
        text: document.body.innerText, html: de.outerHTML,
        cut: document.querySelectorAll('.dotplot, .hands, .flow, .toast, a.plant-name').length,
        plantLinks: document.querySelectorAll('.strip a[href="#plant"]').length,
        lk: [...document.querySelectorAll('.lk')].map(e => e.textContent) }; }""")
    tag = f"{state} {w}x{h} #{frag}"
    check("no sideways scroll", m["scrollWidth"] <= m["vw"] and not m["wide"], f"{tag}: scrollWidth {m['scrollWidth']} > {m['vw']} or {m['wide']}")
    check("census self-check", m["census"] == "ok" and m["c"]["ok"], f"{tag}: {m['c']}")
    if state == "hundred":
        check("100 agents in 13 lines", m["c"]["total"] == 100 and m["c"]["lines"] == 13, f"{tag}: {m['c']['total']} in {m['c']['lines']}")
    check("no focus stop on a mark", m["markStops"] == 0, f"{tag}: {m['markStops']}")
    check("one h1", m["h1"] == 1, f"{tag}: {m['h1']} h1")
    check("no shell command text", not any(SHELL.search(line) for line in m["text"].splitlines()), f"{tag}: " + str([x for x in m["text"].splitlines() if SHELL.search(x)][:2]))
    check("no live region at rest", m["live"] == 0, f"{tag}: {m['live']}")
    check("cut features are gone", m["cut"] == 0 and "Show in Herdr" not in m["html"] and "Hands" not in m["text"], tag)
    check("one way to Plant in the strip", m["plantLinks"] == 1, f"{tag}: {m['plantLinks']}")
    check("no landed entry", not any("landed" in x.lower() for x in m["lk"]) and not (frag == "plant" and "landed" in m["text"].lower()), tag)
    if frag in ("plant", "shift"):
        leaks = page.evaluate("""() => SFUdata().stations.filter(s => s.work.src === 'prompt' && s.work.text && document.documentElement.outerHTML.includes(s.work.text)).length""")
        check("no prompt line on Plant or in the activity", leaks == 0, f"{tag}: {leaks}")
    sizes = page.evaluate("""() => { const bad = [], phone = innerWidth <= 760;
      for (const e of document.querySelectorAll('a[href], button, select, summary, textarea')) {
        if (e.classList.contains('skip') || e.closest('[hidden]') || !e.getClientRects().length) continue;
        const r = e.getBoundingClientRect();
        if (r.width < 23.5 || r.height < 23.5) bad.push('small ' + e.tagName + ' ' + e.textContent.trim().slice(0, 24) + ' ' + Math.round(r.width) + 'x' + Math.round(r.height));
        else if (phone && (e.tagName === 'BUTTON' || e.tagName === 'SELECT') && r.height < 43.5) bad.push('low ' + e.textContent.trim().slice(0, 24) + ' ' + Math.round(r.height));
      } return bad; }""")
    check("target sizes", not sizes, f"{tag}: {sizes[:4]}")
    results["screens"].append({"state": state, "viewport": f"{w}x{h}", "screen": frag, "height": m["height"], "elements": m["elements"], "focus_stops": m["stops"], "marks": m["marks"], "h2": m["h2"]})
    if shots and (state in ("normal", "hundred") or frag in ("plant", "capacity")) and not frag.startswith("line-search"):
        page.screenshot(path=str(shots / f"{state}-{w}-{re.sub(r'[^a-z0-9-]', '_', frag)}.png"))


def tab_walk(page, tag):
    """Tab through the page: no focused element may be under the strip or the bottom bar."""
    page.evaluate("() => { document.activeElement && document.activeElement.blur(); scrollTo(0, 0); }")
    bad, seen = [], 0
    for _ in range(140):
        page.keyboard.press("Tab")
        r = page.evaluate("""() => { const e = document.activeElement; if (!e || e === document.body) return null;
          const r = e.getBoundingClientRect(), bar = document.getElementById('tabs-bottom').getBoundingClientRect(), strip = document.getElementById('strip').getBoundingClientRect();
          const inMain = !!e.closest('#main');
          return { inMain, key: e.tagName + ' ' + e.textContent.trim().slice(0, 30), top: r.top, bottom: r.bottom, barTop: bar.height ? bar.top : innerHeight, stripBottom: strip.bottom, onMark: e.classList.contains('mk') }; }""")
        if not r:
            continue
        seen += 1
        if r["onMark"]:
            bad.append("mark " + r["key"])
        if r["inMain"] and (r["bottom"] > r["barTop"] + 1 or r["top"] < r["stripBottom"] - 1):
            bad.append(f"{r['key']} top {r['top']:.0f} bottom {r['bottom']:.0f} bar {r['barTop']:.0f}")
    check("focus is never under the strip or the bottom bar", not bad and seen > 5, f"{tag}: {bad[:3]} seen {seen}")


def scenarios(page, vp, errors):
    w, h = vp
    phone = w <= 760
    page.evaluate("() => SFUsetState('normal')")
    # A row of Needs you on Plant opens its own detail.
    goto(page, "plant")
    first = page.locator(".plant-needs a.need-row").first
    href = first.get_attribute("href")
    title = first.locator(".title").inner_text()
    first.click()
    page.wait_for_function("h => location.hash === h", arg=href)
    settle(page)
    if phone:
        st = page.evaluate("""() => ({ open: !document.getElementById('sheet').hidden, inside: document.getElementById('sheet').contains(document.activeElement),
          role: document.getElementById('sheet').getAttribute('role'), modal: document.getElementById('sheet').getAttribute('aria-modal'),
          label: !!document.getElementById(document.getElementById('sheet').getAttribute('aria-labelledby')), inert: document.getElementById('main').inert,
          text: document.getElementById('sheet').innerText })""")
        check("phone sheet is a dialog", st["open"] and st["inside"] and st["role"] == "dialog" and st["modal"] == "true" and st["label"] and st["inert"] and title in st["text"], f"{w}: {st}")
        stay = True
        for key in ["Tab"] * 9 + ["Shift+Tab"] * 5:
            page.keyboard.press(key)
            stay = stay and page.evaluate("() => document.getElementById('sheet').contains(document.activeElement)")
        check("Tab is trapped in the sheet", stay, f"{w}")
        page.keyboard.press("Escape")
        back = page.evaluate("() => ({ hidden: document.getElementById('sheet').hidden, on: document.activeElement.className, inert: document.getElementById('main').inert, cur: document.activeElement.getAttribute('aria-current') })")
        check("Escape closes the sheet and focus returns to the row", back["hidden"] and "need-row" in back["on"] and not back["inert"], f"{w}: {back}")
        # Open by keyboard from the list, close with the button.
        page.keyboard.press("Enter")
        page.wait_for_function("() => !document.getElementById('sheet').hidden")
        page.locator("#sheet [data-close]").click()
        back = page.evaluate("() => ({ hidden: document.getElementById('sheet').hidden, on: document.activeElement.className })")
        check("Close button closes the sheet and focus returns to the row", back["hidden"] and "need-row" in back["on"], f"{w}: {back}")
        omitted = page.evaluate("() => { location.hash = '#plant'; return null; }")
        page.wait_for_function("() => location.hash === '#plant'")
        settle(page)
        txt = page.locator(".omitted").first.inner_text()
        rows = page.locator(".plant-needs a.need-row").count()
        total = page.evaluate("() => document.querySelectorAll('#tabs-bottom .badge')[0].textContent")
        check("phone link names the omitted current rows", rows == 2 and f"{int(total) - 2} more current rows are not shown" in txt, f"{w}: {rows} {txt}")
        check("no activity preview on a phone", page.locator(".plant-activity").is_hidden(), f"{w}")
        for frag in ("plant", "needs", "line-campaign:search-rework", "station-agent-4101", "capacity", "shift"):
            goto(page, frag)
            tab_walk(page, f"{w} #{frag}")
        goto(page, "line-campaign:search-rework")
        page.evaluate("() => scrollTo(0, 0)")
        nl = page.evaluate("() => { const e = document.querySelector('.nowline'), r = e.getBoundingClientRect(); return { bottom: r.bottom, bar: document.getElementById('tabs-bottom').getBoundingClientRect().top, text: e.innerText }; }")
        check("phone line shows a current agent and its task on the first screen", nl["bottom"] < nl["bar"] and "agent-4101" in nl["text"] and "Sequencing" in nl["text"], f"{w}: {nl}")
    else:
        d = page.evaluate("() => ({ detail: document.getElementById('detail').innerText, cur: document.querySelectorAll('a.need-row[aria-current=true]').length, sheet: document.getElementById('sheet').hidden })")
        check("a Plant row opens its own detail", title in d["detail"] and d["cur"] == 1 and d["sheet"], f"{w}: {d}")
        goto(page, "plant")
        check("at most three activity entries on Plant", page.locator(".plant-activity li.log-row").count() <= 3, f"{w}")
    # The open decision older than 24 hours with no waiter stays current.
    goto(page, "needs")
    old = page.locator('a.need-row[href="#needs-n13"]').inner_text()
    check("old open decision stays current", "open 1 d" in old and "no waiter" in old, old)
    counts = page.evaluate("() => { const s = SFUdata().standing.reduce((m, g) => m + g.count, 0); return [s, document.querySelector('.standing summary').innerText]; }")
    goto(page, "plant")
    ptxt = page.locator('a[href="#needs-standing"]').inner_text()
    check("standing fold is the same on Plant and Needs", str(counts[0]) in counts[1] and str(counts[0]) in ptxt, f"{counts} {ptxt}")
    # Capacity: the named fresh risk and its age are in the first view.
    goto(page, "capacity")
    page.evaluate("() => scrollTo(0, 0)")
    cap = page.evaluate("() => { const r = document.querySelector('.hot-row'), b = r.getBoundingClientRect(); const bar = document.getElementById('tabs-bottom').getBoundingClientRect(); return { bottom: b.bottom, limit: bar.height ? bar.top : innerHeight, text: r.innerText }; }")
    check("named context risk with its age in the first view of Capacity", cap["bottom"] <= cap["limit"] and "agent-4107" in cap["text"] and "92% used" in cap["text"] and "measured" in cap["text"], f"{w}: {cap}")
    body = page.locator("#main").inner_text().lower()
    check("no price or cost claim", "cost" not in body and "$" not in body and "pricing is not available" in body, f"{w}")
    check("quota rows and the row for an unknown subscription", "subscription not known" in body and "a window with no name" in body and "% used" in body and "% left" in body, f"{w}")
    # Each action opens its own preview.
    titles = {}
    for frag, act, must in (("station-agent-4101", "write", "next turn"), ("station-agent-4131", "write", "needs an owner decision"),
                            ("station-agent-4131", "ack", "Only the oldest delivery to you can be acknowledged"), ("station-agent-4131", "reply", "Not available today"),
                            ("station-agent-4105", "cancel", "one recipient"), ("needs-n8", "cancel", "Only a delivery that is still in a queue can be cancelled"), ("capacity", "usage", "leaves the page")):
        goto(page, frag)
        if phone and frag.startswith("needs-"):
            # On a phone the detail is in the sheet. The preview takes its place, and Escape goes back to the row.
            page.locator(f'#sheet button[data-act="{act}"]').first.click()
            st = page.evaluate("() => ({ title: document.getElementById('sheet-h').innerText, text: document.getElementById('sheet').innerText, inside: document.getElementById('sheet').contains(document.activeElement) })")
            page.keyboard.press("Escape")
            row = page.evaluate("() => document.activeElement.className")
            check("on a phone a preview replaces the sheet and Escape returns to the row", must in st["text"] and st["inside"] and "need-row" in row, f"{w}: {st} {row}")
            titles[frag + act] = st["title"]
            continue
        btn = page.locator(f'#main button[data-act="{act}"]').first
        btn.focus()
        page.keyboard.press("Enter")
        st = page.evaluate("() => ({ open: !document.getElementById('sheet').hidden, title: (document.getElementById('sheet-h') || {}).innerText, text: document.getElementById('sheet').innerText, inside: document.getElementById('sheet').contains(document.activeElement) })")
        check("each action opens its own honest preview", st["open"] and st["inside"] and must in st["text"] and "Nothing is sent" in st["text"], f"{w} {frag} {act}: {st}")
        titles[frag + act] = st["title"]
        page.keyboard.press("Escape")
        back = page.evaluate("a => document.activeElement.getAttribute('data-act') === a && document.getElementById('sheet').hidden", act)
        check("focus returns to the action button", back, f"{w} {frag} {act}")
    check("previews of different actions differ", len(set(titles.values())) == len(titles), str(titles))
    # Focus, selection and scroll survive a re-render.
    goto(page, "shift")
    page.locator('button[data-shift="24 hours"]').focus()
    page.keyboard.press("Enter")
    kept = page.evaluate("() => [document.activeElement.getAttribute('data-shift'), document.activeElement.getAttribute('aria-pressed')]")
    check("focus stays on a filter after the re-render", kept == ["24 hours", "true"], str(kept))
    tot = page.evaluate("() => { const d = SFUdata(); return [d.totals['24 hours'].all, document.querySelectorAll('.log-list li').length, d.logCap, document.querySelector('.chip[data-kind=all] .num').textContent]; }")
    check("totals are independent of the visible list", tot[1] == tot[2] and tot[0] > tot[1] and int(tot[3]) == tot[0], str(tot))
    page.locator('button[data-shift="8 hours"]').click()
    goto(page, "plant")
    page.evaluate("() => scrollTo(0, 240)")
    y = page.evaluate("() => { SFUsetState('normal'); return scrollY; }")
    check("scroll stays after a re-render", abs(y - 240) < 2 or page.evaluate("() => document.documentElement.scrollHeight - innerHeight") < 240, str(y))
    # Going back in the history returns to the place that was left.
    left = page.evaluate("() => { const a = document.querySelector('.line-row a.name'); a.scrollIntoView({ block: 'center' }); const y = scrollY; a.click(); return y; }")
    settle(page)
    top = page.evaluate("() => scrollY")
    page.go_back()
    settle(page)
    y2 = page.evaluate("() => [scrollY, location.hash]")
    check("going back returns to the place that was left", left > 0 and top == 0 and y2[1] == "#plant" and abs(y2[0] - left) < 2, f"{left} {top} {y2}")
    page.locator('a.skip').focus()
    page.keyboard.press("Enter")
    check("the skip link moves focus to the content and keeps the screen", page.evaluate("() => document.activeElement.id === 'main' && location.hash === '#plant'"), "")
    # Escape closes the list of sources and gives focus back to its button.
    page.locator("#fresh").click()
    page.keyboard.press("Escape")
    check("Escape closes the sources and returns focus", page.evaluate("() => document.getElementById('sources').hidden && document.activeElement.id === 'fresh'"), f"{w}")
    # Hundred: owner gates stay in view in a long list; the flood is one row.
    page.evaluate("() => SFUsetState('hundred')")
    goto(page, "line-campaign:search-rework")
    g = page.evaluate("() => { const rows = [...document.querySelectorAll('.gates')][0].querySelectorAll('.gate'); return { first: [...rows].slice(0, 2).map(r => r.innerText.includes('waits for you')), total: SFUdata().lines[0].gates.length, fold: !!document.querySelector('details.fold summary'), plate: document.querySelectorAll('#main h2.plate')[0].innerText }; }")
    check("owner gates stay first in a long list of gates", all(g["first"]) and g["total"] >= 15 and g["fold"] and "2 wait for you" in g["plate"].lower(), str(g))
    goto(page, "needs")
    grp = page.evaluate("() => ({ group: !!document.querySelector('a[href=\"#needs-g-turn-ended\"]'), firstKinds: [...document.querySelectorAll('.need-list > ul')][0].innerText })")
    check("repeated causes are one row and owner questions come first", grp["group"] and "QUESTION" in grp["firstKinds"].upper(), str(grp)[:200])
    # Stale: browsing works, actions with an effect are off, with the reason.
    page.evaluate("() => SFUsetState('stale')")
    goto(page, "station-agent-4101")
    s = page.evaluate("() => ({ off: [...document.querySelectorAll('#main button[data-act=write], #main button[data-act=ack], #main button[data-act=cancel], #main button[data-act=reply]')].every(b => b.disabled), n: document.querySelectorAll('#main button[data-act=write]').length, note: document.querySelector('.off-note').innerText, banner: document.getElementById('banner').innerText })")
    check("stale: actions are off with the reason", s["off"] and s["n"] == 1 and "first fresh snapshot" in s["note"] and "first fresh snapshot" in s["banner"], str(s))
    page.locator(".crumb a").nth(1).click()
    page.wait_for_function("() => decodeURIComponent(location.hash) === '#line-campaign:search-rework'")
    settle(page)
    check("stale: browsing works", page.locator("#main h1").inner_text() == "search-rework", "")
    goto(page, "station-agent-4101")
    page.locator("#fresh-snap").click()
    on = page.evaluate("() => ({ on: !document.querySelector('#main button[data-act=write]').disabled, banner: document.getElementById('banner').innerText, note: !!document.querySelector('.off-note'), fresh: document.getElementById('fresh').innerText, focus: document.activeElement.id })")
    check("actions come back with the first fresh snapshot", on["on"] and not on["banner"] and not on["note"] and on["fresh"].startswith("Live") and on["focus"] == "fresh", str(on))
    # Degraded: the healthy token reader still shows; the failed ones keep their age.
    page.evaluate("() => SFUsetState('degraded')")
    goto(page, "capacity")
    body = page.locator("#main").inner_text()
    check("degraded: tokens stay readable and failed sources keep their last good age", "459" in body and "last good" in body and "reader failed at 14:05" in body, body[:200])
    bh = page.evaluate("() => document.getElementById('banner').getBoundingClientRect().height")
    check("degraded banner is short", bh <= (120 if phone else 60), f"{w}: {bh}")
    results.setdefault("banner_height", {})[f"degraded {w}x{h}"] = round(bh)
    # The self-check fails loudly when the census does not add up.
    page.evaluate("() => SFUsetState('normal')")
    n = len(errors)
    res = page.evaluate("() => SFUbreak()")
    vis = page.evaluate("() => !document.getElementById('selfcheck').hidden && document.getElementById('selfcheck').innerText")
    loud = any("Census self-check failed" in e for e in errors[n:])
    check("the census self-check fails loudly", (not res["ok"]) and bool(vis) and "do not add up" in vis and loud, f"{res} {vis}")
    del errors[n:]
    page.evaluate("() => SFUsetState('normal')")
    check("the self-check banner goes away", page.evaluate("() => document.getElementById('selfcheck').hidden"), "")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shots")
    ap.add_argument("--json")
    a = ap.parse_args()
    shots = pathlib.Path(a.shots) if a.shots else None
    if shots:
        shots.mkdir(parents=True, exist_ok=True)
    contrast()
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        for scheme in ("light", "dark"):
            for vp in VIEWPORTS:
                ctx = browser.new_context(viewport={"width": vp[0], "height": vp[1]}, color_scheme=scheme, has_touch=vp[0] <= 760)
                page = ctx.new_page()
                errors, foreign = [], []
                page.on("console", lambda m, e=errors: e.append(m.text) if m.type == "error" else None)
                page.on("pageerror", lambda x, e=errors: e.append(str(x)))
                page.on("request", lambda r, f=foreign: None if r.url.startswith("file://") else f.append(r.url))
                page.goto(URL)
                for state in (STATES if scheme == "light" else ["normal", "hundred"]):
                    page.evaluate("s => SFUsetState(s)", state)
                    for frag in screens_of(page):
                        goto(page, frag)
                        close_dialog(page)
                        measure(page, state + ("" if scheme == "light" else "-dark"), vp, frag, shots)
                if scheme == "light":
                    scenarios(page, vp, errors)
                check("no console or page error", not errors, f"{scheme} {vp}: {errors[:3]}")
                check("no request that is not file://", not foreign, f"{scheme} {vp}: {foreign[:3]}")
                ctx.close()
        browser.close()
    results["fails"] = fails
    if a.json:
        pathlib.Path(a.json).write_text(json.dumps(results, indent=1), encoding="utf-8")
    for name, r in results["checks"].items():
        print(f"{'PASS' if not r['fail'] else 'FAIL'}  {name}: {r['pass']} passed, {r['fail']} failed")
    for f in fails[:60]:
        print("  FAIL " + f[:400])
    print(f"{len(results['screens'])} screen measurements, {len(results['contrast'])} contrast pairs, {len(fails)} failures")
    return 1 if fails else 0


if __name__ == "__main__":
    sys.exit(main())
