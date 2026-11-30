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
STATES = ["normal", "empty", "stale", "degraded", "isolated", "hundred", "none"]
SENTINEL = "SFU-SENTINEL"
SOURCES = ["store", "panes", "windows", "quota", "tokens"]
VIEWPORTS = [(1280, 800), (390, 844), (320, 568)]
SHELL = re.compile(r"(^|\s)(\$ |sudo |git |cairn |herdr |curl |npm |systemctl )|\s--[a-z][a-z-]+")
fails, results = [], {"screens": [], "contrast": [], "checks": {}, "geometry": []}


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
    check("sentinel: no secret-like value reaches the page, its title, an attribute or a link", SENTINEL not in m["html"] and SENTINEL not in page.title(), tag)
    links = page.evaluate("() => [...document.querySelectorAll('a[href]')].map(a => a.getAttribute('href')).filter(h => !h.startsWith('#'))")
    check("no link leaves the page: outside destinations are template text in a preview", not links, f"{tag}: {links[:3]}")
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
                            ("station-agent-4105", "cancel", "one recipient"), ("needs-n1", "board", "exact target is known"), ("station-agent-4114", "reply", "needs an owner decision"), ("capacity", "usage", "leaves the page")):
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


# ---------- round 2 ----------
GEO = """() => { scrollTo(0, 0); const bar = document.getElementById('tabs-bottom').getBoundingClientRect(); const limit = bar.height ? bar.top : innerHeight;
  const strip = document.getElementById('strip').getBoundingClientRect().bottom;
  const rows = [...document.querySelectorAll('.line-rows > .line-row')].map(e => ({ r: e.getBoundingClientRect(), name: (e.querySelector('a.name') || {}).textContent, now: (e.querySelector('.c-now') || {}).textContent }));
  const vis = rows.filter(x => x.r.top >= strip && x.r.bottom <= limit);
  const gates = [...document.querySelectorAll('.plant-needs a.need-row.is-gate')].filter(e => e.getBoundingClientRect().bottom <= limit).length;
  const bad = (document.querySelector('.src-bad') || { getAttribute: () => '', getBoundingClientRect: () => ({ bottom: 0 }) });
  return { limit, whole: vis.length, first: vis.slice(0, 2).map(x => x.name + ' | ' + x.now), gates, page: document.documentElement.scrollHeight, bad: bad.getAttribute('data-bad'), badBottom: bad.getBoundingClientRect().bottom }; }"""
WRONG_CSS = ".plant-top .now { margin-top: 90px !important; } .plant-needs .need-row { min-height: 84px !important; } .line-row { min-height: 150px !important; } .plant-lines { padding-bottom: 900px !important; }"


def geometry(page, vp):
    w, h = vp
    if w == 320:
        return
    need = 8 if w >= 1280 else 2
    name = f"Plant geometry: {'eight whole line rows at 1280x800' if w >= 1280 else 'two whole line rows above the bottom bar at 390x844'}"
    for state in ("hundred", "normal", "isolated"):
        page.evaluate("s => SFUsetState(s)", state)
        goto(page, "plant")
        g = page.evaluate(GEO)
        results["geometry"].append({"example": "correct", "state": state, "viewport": f"{w}x{h}", "whole_rows": g["whole"], "page_height": g["page"], "first": g["first"]})
        check(name, g["whole"] >= need, f"{state}: {g}")
        check("Plant geometry: the first two lines show a name and their states, and a gate row is in view", g["gates"] >= 1 and len(g["first"]) == 2 and all(re.search(r"\w+ \| \d+ agents?: \d", x) for x in g["first"]), f"{state} {w}: {g}")
        if state == "hundred" and w == 390:
            check("Plant geometry: phone page at most 2,500 px with 100 agents in 13 lines", g["page"] <= 2500, f"{g['page']}")
        if state == "isolated":
            check("isolated failure: the one failed source is named in the first view", g["bad"] == "quota" and 0 < g["badBottom"] <= g["limit"], f"{w}: {g}")
    # The wrong example: the spacing of the first repair. The same measurement must fail on it.
    page.evaluate("s => SFUsetState(s)", "hundred")
    goto(page, "plant")
    tag = page.add_style_tag(content=WRONG_CSS)
    g = page.evaluate(GEO)
    results["geometry"].append({"example": "wrong", "state": "hundred", "viewport": f"{w}x{h}", "whole_rows": g["whole"], "page_height": g["page"]})
    check("Plant geometry: the measurement fails on a wrong example", g["whole"] < need and (w != 390 or g["page"] > 2500), f"{w}: {g}")
    tag.evaluate("e => e.remove()")
    g = page.evaluate(GEO)
    check("Plant geometry: the measurement passes again on the correct example", g["whole"] >= need and (w != 390 or g["page"] <= 2500), f"{w}: {g}")
    page.evaluate("s => SFUsetState(s)", "degraded")
    goto(page, "plant")
    g = page.evaluate(GEO)
    results["geometry"].append({"example": "three sources failed", "state": "degraded", "viewport": f"{w}x{h}", "whole_rows": g["whole"], "page_height": g["page"]})
    check("degraded: each of the three failed sources is named in the first view and a line row stays in view", g["bad"] == "panes windows quota" and g["badBottom"] <= g["limit"] and g["whole"] >= 1, f"{w}: {g}")


def open_preview(page, frag, sel, phone):
    goto(page, frag)
    root = "#sheet" if phone and frag.startswith("needs-") else "#main"
    page.locator(f"{root} {sel}").first.click()
    st = page.evaluate("""() => ({ title: document.getElementById('sheet-h').innerText, text: document.getElementById('sheet').innerText,
      live: document.querySelectorAll('#sheet button:not([disabled]):not([data-close]):not([data-act])').length,
      fifo: [...document.querySelectorAll('#sheet ol.fifo li')].map(li => ({ id: li.getAttribute('data-id'), text: li.innerText, ack: [...li.querySelectorAll('button')].filter(b => !b.getAttribute('data-act')).map(b => b.innerText) })) })""")
    page.keyboard.press("Escape")
    close_dialog(page)
    check("previews submit nothing", st["live"] == 0 and "Nothing is sent" in st["text"], f"{frag} {sel}: {st['title']}")
    return st


def round2(page, vp, errors):
    w, h = vp
    phone = w <= 760
    geometry(page, vp)
    # Capacity: the named fresh risk and one scoped usage figure, unscrolled.
    page.evaluate("() => SFUsetState('hundred')")
    goto(page, "capacity")
    page.evaluate("() => scrollTo(0, 0)")
    c = page.evaluate("""() => { const bar = document.getElementById('tabs-bottom').getBoundingClientRect(), limit = bar.height ? bar.top : innerHeight;
      const a = document.querySelector('.hot-row'), b = document.querySelector('.least-row'); return { limit, risk: a.getBoundingClientRect().bottom, use: b.getBoundingClientRect().bottom, riskText: a.innerText, useText: b.innerText }; }""")
    results.setdefault("capacity_first_view", {})[f"{w}x{h}"] = {"limit": round(c["limit"]), "risk_bottom": round(c["risk"]), "usage_bottom": round(c["use"])}
    check("Capacity: the named fresh risk and one scoped usage figure are in the unscrolled view",
          c["risk"] <= c["limit"] and c["use"] <= c["limit"] and c["risk"] < c["use"] and "agent-4107" in c["riskText"] and "measured" in c["riskText"]
          and re.search(r"^Quota of agy-a\s*: 91% used of the allowance of this window", c["useText"]) and re.search(r"agent-4107\s+(.|\n)*Context: 92% used", c["riskText"]) and "a window with no name" in c["useText"] and "read 4 min ago" in c["useText"], f"{w}: {c}")
    body = page.locator("#main").inner_text()
    check("invalid or expired percentages show 'not known' and are never the lowest", "outside 0 to 100" in body and "104%" not in body and "-3%" not in body and "not a current reading" in body and "4% left" not in body, f"{w}")
    goto(page, "station-agent-4137")
    body = page.locator("#main").inner_text()
    check("an out-of-range context percentage shows 'not known'", "not known" in body and "131" not in body and page.evaluate("() => SFUcensus.ok"), f"{w}")
    # Addendum: the handoff words of a gate, and two labelled figures on a phone.
    for state in ("normal", "hundred"):
        page.evaluate("s => SFUsetState(s)", state)
        goto(page, "plant")
        a = page.evaluate("""() => { scrollTo(0, 0); const bar = document.getElementById('tabs-bottom').getBoundingClientRect(), limit = bar.height ? bar.top : innerHeight, top = document.getElementById('strip').getBoundingClientRect().bottom;
          const box = e => { const r = e.getBoundingClientRect(); return { text: e.innerText.trim(), seen: r.width > 0 && r.top >= top && r.bottom <= limit && r.left >= 0 && r.right <= innerWidth, cut: e.scrollWidth > e.clientWidth + 1, h: Math.round(e.closest('a').getBoundingClientRect().height) }; };
          return { gates: [...document.querySelectorAll('.plant-needs a.need-row.is-gate')].map(r => box(r.querySelector('.handoff'))), other: [...document.querySelectorAll('.plant-needs a.need-row:not(.is-gate) .handoff')].map(e => e.innerText.trim()),
            q: box(document.querySelector('.tile .cap-q')), c: box(document.querySelector('.tile .cap-c')), hrefs: [...document.querySelectorAll('.plant-needs a')].map(x => x.getAttribute('href')) }; }""")
        results.setdefault("addendum", {})[f"{state} {w}x{h}"] = a
        g0 = a["gates"][0]
        if w != 320:
            check("ADD-Q3: the handoff words of the first gate are visible in the unscrolled Plant frame", g0["text"] == "Answer on the board" and g0["seen"] and not g0["cut"] and g0["h"] <= (64 if phone else 34)
                  and all(x["seen"] and not x["cut"] and re.match(r"^(Answer on the board|Write (your decision |your answer )?to agent-\d+)", x["text"]) for x in a["gates"])
                  and not any(a["other"]) and all(x.startswith("#needs") for x in a["hrefs"]), f"{state} {w}: {a['gates']}")
        if w == 390:
            check("ADD-Q6: context risk and quota are labelled apart in the unscrolled phone frame of Plant", a["c"]["text"].startswith("Context of agent-4107: 92% used") and a["q"]["text"].startswith("Quota of agy-a, this window: 91% used")
                  and a["c"]["seen"] and a["q"]["seen"] and not a["c"]["cut"] and not a["q"]["cut"], f"{state}: {a['q']} {a['c']}")
        elif not phone:
            check("ADD-Q6: the same two labels are on the desktop Plant", a["c"]["text"].startswith("Context of agent-4107: 92% used") and a["q"]["text"].startswith("Quota of agy-a, this window: 91% used") and a["c"]["seen"] and a["q"]["seen"], f"{state}: {a['q']} {a['c']}")
    if w == 390:
        check("ADD-Q6: context risk and quota are labelled apart in the unscrolled phone frame of Capacity", c["risk"] <= c["limit"] and c["use"] <= c["limit"] and "Context: 92% used" in c["riskText"] and "agent-4107" in c["riskText"] and c["useText"].startswith("Quota of agy-a"), f"{c}")
    page.evaluate("() => SFUsetState('hundred')")
    # Needs you: keys, order, gates.
    goto(page, "needs")
    keys = page.evaluate("() => [...document.querySelectorAll('.need-list a.need-row')].map(a => a.getAttribute('data-key'))")
    check("Needs you: every row has a typed key, and no key is used twice", keys and all(re.match(r"^[a-z]+:[a-z0-9-]+$", k or "") for k in keys) and len(set(keys)) == len(keys), f"{keys}")
    items = page.evaluate("() => SFUneeds()")
    order = {"answer": 0, "unblock": 1, "look": 2}
    want = sorted(items, key=lambda n: (not n["gate"], -n["w"], order[n["group"]], n["newest"], n["key"]))
    ids = [n["id"] for n in items]
    check("Needs you: gates first, then waiters, group, newest, key", ids == [n["id"] for n in want] and ids[:4] == ["n1", "n2", "n14", "n13"] and all(n["gate"] for n in items[:4]) and not any(n["gate"] for n in items[4:]), f"{ids}")
    check("Needs you: the ordinary row n3 is below the gates, and n7 with two waiters is above it", ids.index("n3") >= 4 and ids.index("n7") < ids.index("n3"), f"{ids}")
    dom = page.evaluate("() => [...document.querySelectorAll('.need-list a.need-row')].map(a => a.getAttribute('href').slice(7))")
    check("Needs you: the list on the screen has the same order as the data", dom == ids, f"{dom} {ids}")
    n0 = len(ids)
    n1 = page.evaluate("() => { SFUmutate(d => { const c = JSON.parse(JSON.stringify(d.needs.find(n => n.id === 'n3'))); c.id = 'n3-again'; d.needs.push(c); }); return SFUneeds().length; }")
    check("Needs you: two readings of one source are one row", n1 == n0, f"{n0} {n1}")
    page.evaluate("() => SFUsetState('hundred')")
    goto(page, "plant")
    p = page.evaluate("""() => ({ rows: [...document.querySelectorAll('.plant-needs a.need-row')].map(a => [a.getAttribute('href').slice(7), a.classList.contains('is-gate')]),
      out: [...document.querySelectorAll('.gates-out a')].map(a => a.textContent), label: (document.querySelector('.gates-out .g-n') || {}).textContent || '' })""")
    if phone:
        check("Needs you: a phone counts and names the gates that it does not show", [r[0] for r in p["rows"]] == ["n1", "n2"] and p["out"] == ["May the cutover run during the day?", "Keep the nightly export on the old machine until the new one has run for a week?"] and "2" in p["label"], f"{w}: {p}")
    else:
        check("Needs you: the desktop fixture shows four gates", [r[0] for r in p["rows"]] == ["n1", "n2", "n14", "n13"] and all(r[1] for r in p["rows"]) and not p["out"], f"{p}")
    # Plant: the oldest unanswered requests.
    u = page.evaluate("""() => { const d = document.querySelector('.plant-pairs details'); d.open = true; const rows = [...d.querySelectorAll('li.pair')];
      return { n: rows.length, head: d.querySelector('summary').innerText, sender: rows.every(r => r.querySelector('a[href^="#station-"]')), arrow: rows.every(r => r.querySelector('.arrow')), text: d.innerText,
        all: SFUdata().stations.reduce((m, s) => m + s.asked.length, 0), what: SFUdata().stations.flatMap(s => s.asked.map(a => a.what)).filter(t => t && d.innerText.includes(t)).length }; }""")
    check("Plant: the oldest unanswered requests, five at most, with direction, age and a link to the sender",
          u["n"] == 5 and u["all"] == 7 and "5 OLDEST OF 7" in u["head"].upper() and u["sender"] and u["arrow"] and "2 h 10" in u["text"] and "not the list of registered waits" in u["text"] and u["what"] == 0, f"{w}: {u}")
    # Deliveries: one ID for one recipient.
    dl = page.evaluate("""() => { const d = SFUdata(), ids = d.messages.map(m => m.id), rows = d.needs.filter(n => n.deliveries);
      const all = rows.flatMap(n => n.deliveries); return { ids: ids.length, uniq: new Set(ids).size, all: all.length, alluniq: new Set(all).size,
        match: rows.every(n => n.deliveries.every(x => (d.messages.find(m => m.id === x) || {}).to === n.station)), flood: rows.length }; }""")
    check("deliveries: every recipient has its own delivery ID", dl["ids"] == dl["uniq"] and dl["all"] == dl["alluniq"] == 14 and dl["match"] and dl["flood"] == 12, f"{dl}")
    # Action previews.
    page.evaluate("() => SFUsetState('normal')")
    st = open_preview(page, "station-agent-4111", 'button[data-act="cancel"][data-arg="d-25"]', phone)
    check("preview: cancel one delivery names its ID, its group, its siblings and whether its reply counts",
          "d-25" in st["title"] and "rg-24" in st["text"] and "d-24 to agent-4112" in st["text"] and "d-26 to agent-4115" in st["text"] and "does not change them" in st["text"] and "After the cancel it does not count" in st["text"] and "(one recipient)" in st["text"], st["text"][:300])
    st = open_preview(page, "station-agent-4111", 'button[data-act="cancel"][data-arg="d-26"]', phone)
    check("preview: a leased target is shown as unavailable with the reason", "not available now" in st["title"] and "under a lease" in st["text"], st["text"][:200])
    st = open_preview(page, "station-agent-4131", 'button[data-act="cancel"][data-arg="d-27"]', phone)
    check("preview: an agent in no campaign is shown as unavailable with the reason", "not available today" in st["title"] and "in no campaign" in st["text"] and "owner decision 3" in st["text"], st["text"][:200])
    st = open_preview(page, "station-agent-4163", 'button[data-act="waitcancel"]', phone)
    check("preview: an agent in no campaign is shown as unavailable with the reason", "not available today" in st["title"] and "in no campaign" in st["text"], st["text"][:200])
    goto(page, "needs-n8")
    close_dialog(page)
    fin = page.evaluate("() => { location.hash = '#station-agent-4165'; return null; }")
    goto(page, "station-agent-4165")
    fin = page.evaluate("() => ({ cancel: document.querySelectorAll('#main button[data-act=cancel]').length, text: document.getElementById('main').innerText, ids: ['d-12', 'd-22', 'd-23'].every(x => document.getElementById('main').innerText.includes(x)) })")
    check("a final delivery offers no cancel and says why", fin["cancel"] == 0 and "not in a queue: no cancel" in fin["text"] and fin["ids"], str(fin)[:200])
    na = page.evaluate("() => { location.hash = '#station-agent-4131'; return null; }")
    goto(page, "station-agent-4131")
    na = page.evaluate("() => [...document.querySelectorAll('#main button[data-na]')].map(b => b.innerText)")
    check("an unavailable operation says so on its button, before it is opened", len(na) >= 3 and all("not available" in x for x in na), f"{na}")
    st = open_preview(page, "station-agent-4101", 'button[data-act="waitcancel"][data-arg="w-07"]', phone)
    check("preview: cancel a wait that the agent owns", "w-07" in st["title"] and "The wait belongs to this agent" in st["text"] and "No delivery is cancelled" in st["text"], st["text"][:200])
    st = open_preview(page, "station-agent-4111", 'button[data-act="read"][data-arg="d-25"]', phone)
    check("preview: read one message on purpose", "d-25" in st["title"] and "on purpose" in st["text"] and "at most 2,000 characters" in st["text"] and "does not acknowledge" in st["text"] and "one sentence on where your writer is" in st["text"] and "Status of the writers" not in st["text"], st["text"][:200])
    st = open_preview(page, "station-agent-4111", 'button[data-act="write"]', phone)
    check("preview: write and replace my notice", "replace my notice" in st["title"] and "Replace notice d-28" in st["text"] and "next turn" in st["text"], st["text"][:200])
    both = []
    for agent in ("agent-4114", "agent-4131"):
        st = open_preview(page, "station-" + agent, 'button[data-act="reply"]', phone)
        b = page.evaluate("() => { const b = document.querySelector('#main button[data-act=reply]'); return [b.getAttribute('data-na'), b.innerText]; }")
        both.append(b[0] == "needs an owner decision" and "not available: needs an owner decision" in b[1] and agent in st["title"] and "not available today" in st["title"]
                    and "needs an owner decision" in st["text"] and "Send the reply" not in st["text"] and "exists today" not in st["text"])
    check("R8-R1: Reply is 'needs an owner decision' on the screen of a campaign member and of an agent in no campaign", both == [True, True], str(both))
    st = open_preview(page, "station-agent-4131", 'button[data-act="ack"]', phone)
    f = st["fifo"]
    check("preview: FIFO acknowledge keeps the next eligible item reachable under a lease or a retry",
          [x["id"] for x in f][:2] == ["d-08", "d-11"] and "Under a lease" in f[0]["text"] and "tried again" in f[0]["text"] and not f[0]["ack"] and len(f[1]["ack"]) == 1 and "d-11" in f[1]["ack"][0]
          and sum(len(x["ack"]) for x in f) == 1 and all("Not yet" in x["text"] for x in f[2:]) and "Only the oldest delivery to you can be acknowledged" in st["text"], str(f)[:300])
    st = open_preview(page, "needs-n1", 'button[data-act="board"]', phone)
    page.evaluate("() => SFUsetState('hundred')")
    st2 = open_preview(page, "needs-n14", 'button[data-act="board"]', phone)
    check("preview: the board target is exact, or the page says that it is not known", "q-31" in st["title"] and "exact target is known" in st["text"] and "exact question is not known" in st2["title"], st["title"] + " / " + st2["title"])
    # Privacy.
    raw = page.evaluate("() => JSON.stringify(SFU.build('hundred', { failed: ['quota'] })).split(SFU.sentinel).length - 1")
    proj = page.evaluate("() => JSON.stringify(SFUdata()).includes(SFU.sentinel)")
    check("sentinel: the raw data carries the sentinels, and the projection carries none", raw >= 7 and not proj, f"{raw} {proj}")
    seen = 0
    for frag in ("station-agent-4134", "station-agent-4135", "station-agent-4101", "station-agent-4122", "line-project:orchard", "line-campaign:docs-refresh", "needs-n9", "plant", "shift"):
        goto(page, frag)
        html = page.evaluate("() => document.documentElement.outerHTML + document.title + location.href + JSON.stringify(Object.assign({}, sessionStorage)) + JSON.stringify(Object.assign({}, localStorage))")
        seen += SENTINEL in html or "password=" in html or "api_key" in html
        close_dialog(page)
    st = open_preview(page, "station-agent-4122", 'button[data-act="read"][data-arg="d-15"]', phone)
    check("sentinel: a field with a secret-like value is left out whole, also in a message that is read on purpose", seen == 0 and SENTINEL not in st["text"] and "Bearer" not in st["text"] and "Text withheld" in st["text"], f"{seen} {st['text'][:200]}")
    goto(page, "station-agent-4134")
    check("sentinel: the row says that its text is withheld, and nothing is masked in place", "Text withheld" in page.locator("#main").inner_text() and "Rotate the staging login" not in page.locator("#main").inner_text(), "")
    goto(page, "station-agent-4101")
    body = page.locator("#main").inner_text()
    check("Station shows no task text of a helper conversation", "helper 1" in body.lower() and "Reads the plan" not in body and "Lists the open review findings" not in body and "does not show its task text" in body, body[:100])
    # Failures: each source apart, on every screen.
    screens = ("plant", "needs", "capacity", "shift", "line-campaign:search-rework", "station-agent-4101")
    for k in SOURCES:
        page.evaluate("() => SFUsetState('normal')")
        page.evaluate("k => SFUfail(k)", k)
        other = "tokens" if k != "tokens" else "quota"
        ok, detail = True, ""
        for frag in screens:
            goto(page, frag)
            s1 = page.evaluate("""() => ({ bad: (document.querySelector('.src-bad') || { getAttribute: () => '' }).getAttribute('data-bad'),
              st: [...document.querySelectorAll('#sources dd')].map(d => d.getAttribute('data-src') + ':' + d.getAttribute('data-status')).join(' '), src: document.getElementById('sources').innerHTML,
              write: [...document.querySelectorAll('#main button[data-act=write]')].map(b => b.disabled), h1: document.querySelectorAll('#main h1').length })""")
            good = s1["bad"] == k and s1["st"].count("failed") == 1 and f"{k}:failed" in s1["st"] and "connect refused" not in s1["src"] and s1["h1"] == 1
            good = good and all(x == (k == "store") for x in s1["write"])
            if not good:
                ok, detail = False, f"{k} {frag}: {s1['bad']} {s1['st']} {s1['write']}"
        check("each source fails apart on every screen, with a fixed reason and no raw message", ok, detail)
        both = page.evaluate("([a, b]) => { SFUfail(b); SFUrecover(a); return (document.querySelector('.src-bad') || { getAttribute: () => '' }).getAttribute('data-bad'); }", [k, other])
        none = page.evaluate("b => { SFUrecover(b); return [!!document.querySelector('.src-bad'), document.getElementById('fresh').innerText, document.querySelector('#main button[data-act=write]').disabled]; }", other)
        check("each source recovers apart: one that comes back does not clear another", both == other and none[0] is False and none[1].startswith("Live ·") and none[2] is False, f"{k}: {both} {none}")
    reasons = page.evaluate("() => { SFUsetState('degraded'); SFUfail('tokens'); return [...document.querySelectorAll('#sources dd.bad')].map(d => d.textContent.match(/\\(([^)]*)\\)/)[1]); }")
    check("failed sources show fixed reason codes only", sorted(set(reasons)) == ["failed, no further detail", "no answer", "timed out"], f"{reasons}")
    # Last good values carry their age and raise no alarm.
    page.evaluate("() => { SFUsetState('normal'); SFUfail('quota'); SFUfail('windows'); SFUfail('tokens'); }")
    goto(page, "capacity")
    lg = page.evaluate("""() => ({ low: document.querySelectorAll('#main .q-row .q-bar.low, #main .q-row .q-bar i, #main .q-row .amber:not(.q-age), #main .least-row .amber, #main .red, #main .hotbar').length,
      text: document.getElementById('main').innerText })""")
    goto(page, "plant")
    lp = page.evaluate("() => ({ alarm: document.querySelectorAll('.tile[href=\"#capacity\"] .amber, .tile[href=\"#capacity\"] .red, .line-row .red').length, tile: document.querySelector('.tile[href=\"#capacity\"]').innerText })")
    check("last good values carry their age and raise no alarm", lg["low"] == 0 and "last good reading, reader failed at 13:00" in lg["text"].lower() and "last good reading, 20 min old" in lg["text"].lower() and "when the reader last worked" in lg["text"].lower()
          and lp["alarm"] == 0 and "last good" in lp["tile"], f"{w}: {lg['low']} {lp}")
    # The snapshot: scope, epoch, age and health.
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "station-agent-4101")
    here = "station:agent-4101"
    ok = {"epoch": 7, "scope": here, "age": 2, "healthy": True, "store": "ok"}
    cases = [(dict(ok, scope="line:other"), False, "another scope"), (dict(ok, age=300), False, "too old"),
             (dict(ok, healthy=False), False, "failed"), (dict(ok, epoch=6), False, "older stream"), (ok, True, "")]
    # Close-out, R9-07: each way in which the guard must refuse, on the route of an agent.
    refuse = [("a snapshot of the scope of Plant on the screen of an agent", dict(ok, scope="plant"), "another scope"), ("no age", {k: v for k, v in ok.items() if k != "age"}, "no valid age"),
              ("an age that is not a number", dict(ok, age="2"), "no valid age"), ("a negative age", dict(ok, age=-1), "no valid age"), ("11 s old, over the 10 s limit", dict(ok, age=11), "too old"),
              ("no word on the store", {k: v for k, v in ok.items() if k != "store"}, "store is healthy"), ("store not healthy in the snapshot", dict(ok, store="lost"), "store is healthy"),
              ("no epoch", {k: v for k, v in ok.items() if k != "epoch"}, "older stream"), ("no scope", {k: v for k, v in ok.items() if k != "scope"}, "another scope")]
    for what, snap, why in refuse:
        r = page.evaluate("o => { const r = SFUsnapshot(o); r.btn = !document.querySelector('#main button[data-act=write]').disabled; r.ack = !document.querySelector('#main button[data-act=ack]').disabled; return r; }", snap)
        check("R9-07: the snapshot guard refuses " + what, r["on"] is False and r["btn"] is False and r["ack"] is False and why in r["why"], f"{snap}: {r}")
    r = page.evaluate("o => { const r = SFUsnapshot(o); r.btn = !document.querySelector('#main button[data-act=write]').disabled; return r; }", dict(ok, age=10))
    check("R9-07: a snapshot that is exactly 10 s old, healthy, of this route and of this epoch passes", r["on"] is True and r["btn"] is True, str(r))
    r = page.evaluate("o => { SFUmutate(d => { d.observed.store = { status: 'lost', at: '14:26', age: 4 }; }); const r = SFUsnapshot(o); r.btn = !document.querySelector('#main button[data-act=write]').disabled; return r; }", ok)
    check("R9-07: a store whose status is lost never passes, also with a good snapshot", r["on"] is False and r["btn"] is False and "store" in r["why"], str(r))
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "station-agent-4101")
    r = page.evaluate("() => { const d = SFUdata(); return { max: d.live.maxAge, scope: d.live.scope, snap: d.live.snapshot.scope, on: !document.querySelector('#main button[data-act=write]').disabled }; }")
    goto(page, "line-campaign:billing-export")
    r2 = page.evaluate("() => { const d = SFUdata(); return { scope: d.live.scope, snap: d.live.snapshot.scope }; }")
    check("R9-07: the limit is 10 s and the scope is the scope of the route that is open", r == {"max": 10, "scope": "station:agent-4101", "snap": "station:agent-4101", "on": True} and r2 == {"scope": "line:campaign:billing-export", "snap": "line:campaign:billing-export"}, f"{r} {r2}")
    goto(page, "station-agent-4101")
    for snap, on, why in cases:
        r = page.evaluate("o => { const r = SFUsnapshot(o); r.btn = !document.querySelector('#main button[data-act=write]').disabled; r.note = (document.querySelector('.off-note') || {}).innerText || ''; r.links = document.querySelectorAll('#main a[href]').length; return r; }", snap)
        check("only a fresh healthy snapshot of the same scope and epoch turns dependent actions on", r["on"] == on and r["btn"] == on and why in r["why"] and (on or why in r["note"]) and r["links"] > 3, f"{snap}: {r}")
    page.evaluate("() => { SFUsetState('stale'); SFUfail('quota'); }")
    goto(page, "station-agent-4101")
    page.locator("#fresh-snap").click()
    r = page.evaluate("() => ({ on: !document.querySelector('#main button[data-act=write]').disabled, bad: (document.querySelector('.src-bad') || { getAttribute: () => '' }).getAttribute('data-bad'), fresh: document.getElementById('fresh').innerText })")
    check("a recovered store does not clear the failure of another source", r["on"] and r["bad"] == "quota" and "1 failed" in r["fresh"], str(r))
    # Census: a failed check, and a missing quota row.
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "plant")
    n = len(errors)
    page.evaluate("() => SFUbreak()")
    r = page.evaluate("() => ({ total: document.querySelector('.total').innerText, bar: !!document.querySelector('.statebar'), note: document.getElementById('main').innerText.includes('counts by state are not shown') })")
    goto(page, "station-agent-4101")
    r2 = page.evaluate("() => ({ off: [...document.querySelectorAll('#main button[data-act=write], #main button[data-act=cancel], #main button[data-act=waitcancel], #main button[data-act=reply]')].every(b => b.disabled), note: document.querySelector('.off-note').innerText, links: document.querySelectorAll('#main a[href]').length, tracker: document.querySelector('#main button[data-act=tracker]').disabled })")
    check("a failed census shows no current total and turns the dependent writes off; browsing stays", "no current total" in r["total"] and not re.search(r"\d+ agents? online", r["total"]) and not r["bar"] and r["note"]
          and r2["off"] and "do not add up" in r2["note"] and r2["links"] > 3 and not r2["tracker"], f"{r} {r2}")
    # Close-out, R5-09: the owner's acknowledgement and the scoped read do not depend on the census.
    goto(page, "station-agent-4131")
    r = page.evaluate("() => ({ ack: [...document.querySelectorAll('#main button[data-act=ack]')].map(b => b.disabled), read: [...document.querySelectorAll('#main button[data-act=read]')].map(b => b.disabled), write: document.querySelector('#main button[data-act=write]').disabled, census: SFUcensus.ok, note: document.querySelector('.off-note').innerText })")
    st = open_preview(page, "station-agent-4131", 'button[data-act="ack"]', phone)
    head = [x for x in st["fifo"] if x["ack"]]
    check("R5-09: with a duplicate census ID, a healthy store and a valid FIFO head, the read and the acknowledgement stay on", r["census"] is False and r["ack"] and not any(r["ack"]) and r["read"] and not any(r["read"]) and r["write"] is True
          and "stay on" in r["note"] and len(head) == 1 and head[0]["id"] == "d-11", f"{r} {head}")
    r = page.evaluate("() => { SFUfail('store'); return { ack: [...document.querySelectorAll('#main button[data-act=ack]')].map(b => b.disabled), read: [...document.querySelectorAll('#main button[data-act=read]')].map(b => b.disabled), note: document.querySelector('.off-note').innerText }; }")
    check("R5-09: a failed store turns the acknowledgement off", r["ack"] and all(r["ack"]) and all(r["read"]) and "store" in r["note"], str(r))
    del errors[n:]
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "capacity")
    r = page.evaluate("() => { const c = SFUmutate(d => { d.quota = d.quota.filter(q => q.account !== 'codex-b'); }); return { ok: c.ok, subs: c.inSubscriptions, total: c.total, text: document.getElementById('main').innerText, banner: document.getElementById('selfcheck').hidden }; }")
    check("a known account binding stays when the service gives no quota row", r["ok"] and r["subs"] == r["total"] and r["banner"] and re.search(r"codex-b\s+codex · \d+ agents online\s+The binding of these agents to this subscription is known", r["text"]), str(r)[:200])
    # Membership order.
    page.evaluate("() => SFUsetState('normal')")
    mo = page.evaluate("""() => ({ later: SFU.home([{ name: 'docs-refresh', joined: 1, roleEdited: 0.1 }, { name: 'billing-export', joined: 99, roleEdited: 50 }], SFU.created)[0],
      swap: SFU.home([{ name: 'billing-export', joined: 1 }, { name: 'docs-refresh', joined: 99 }], SFU.created)[0], tie: SFU.home([{ name: 'b' }, { name: 'a' }], { a: 'x', b: 'x' })[0],
      line: SFUdata().stations.find(s => s.id === 'agent-4116').line, also: SFUdata().stations.find(s => s.id === 'agent-4116').alsoIn.join() })""")
    goto(page, "station-agent-4116")
    check("membership order: the campaign that was created later, equal times by name, never by a role edit",
          mo == {"later": "billing-export", "swap": "billing-export", "tie": "a", "line": "campaign:billing-export", "also": "campaign:docs-refresh"} and "that campaign was created later" in page.locator("#main").inner_text(), str(mo))
    # Fan-in.
    goto(page, "station-agent-4101")
    body = page.locator("#main").inner_text()
    fc = page.evaluate("""() => SFUdata().stations.find(s => s.id === 'agent-4101').fanin.map(f => { const adm = f.members.filter(m => m.admitted), seen = {}; let n = 0;
      f.replies.forEach(r => { if (r.re === f.group && r.to === 'agent-4101' && !r.afterClose && adm.some(m => m.id === r.from && !m.cancelled) && !seen[r.from]) { seen[r.from] = 1; n++; } }); return n + ' of ' + adm.length + ' replied'; })""")
    check("fan-in counts admitted members and counted replies, and names late, duplicate and wrong-destination replies",
          fc == ["2 of 3 replied", "3 of 4 replied", "1 of 2 replied"] and all(x in body for x in fc) and "a reply duplicate (r-43 from agent-4102)" in body and "a reply late (r-37 from agent-4108)" in body
          and "a reply to the wrong destination (r-52 from agent-4105)" in body and "1 of 4 cancelled: agent-4108, still a member of the group" in body, f"{fc}")
    # Close-out, R5-03: the denominator keeps a cancelled member, and a reply that does not match is never counted.
    r = page.evaluate("""() => { const row = () => [...document.querySelectorAll('#main li.pair')].find(li => li.innerText.includes('rg-05')).innerText.replace(/\\s+/g, ' ');
      const f = () => SFUdata().stations.find(s => s.id === 'agent-4101').fanin.find(x => x.group === 'rg-05'); const out = { before: row() };
      SFUmutate(() => { f().replies.push({ id: 'r-97', from: 'agent-4103', to: 'agent-4101' }); }); out.noName = row();
      SFUmutate(() => { f().replies.push({ id: 'r-98', from: 'agent-4103', to: 'agent-4102', re: 'rg-05' }); }); out.wrongTo = row();
      SFUmutate(() => { f().members.find(m => m.id === 'agent-4103').cancelled = true; f().replies.push({ id: 'r-99', from: 'agent-4103', to: 'agent-4101', re: 'rg-05' }); }); out.cancelled = row(); return out; }""")
    check("R5-03: a reply that does not match leaves 2 of 3, and a cancelled member stays in the count",
          all("2 of 3 replied" in r[k] for k in r) and "r-97" in r["noName"] and "does not name this request" in r["noName"] and "to the wrong destination (r-98" in r["wrongTo"]
          and "1 of 3 cancelled: agent-4103" in r["cancelled"] and "from a member whose request was cancelled (r-99" in r["cancelled"], str(r)[:400])
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "plant")
    n = page.evaluate("""() => { const count = () => SFUdata().stations.reduce((m, s) => m + s.asked.length, 0); const out = [count()];
      const add = (from, to, req) => SFUmutate(d => { d.messages.push({ id: 'd-9' + out.length, t: '14:29', from, to, kind: 'reply', req, line: 'campaign:search-rework', text: 'x', body: 'y', state: 'read' }); });
      add('agent-4107', 'agent-4199', 'd-14'); out.push(count()); add('agent-4107', 'agent-4102', 'd-98'); out.push(count()); add('agent-4104', 'agent-4102', 'd-14'); out.push(count());
      add('agent-4107', 'agent-4102', 'd-14'); out.push(count()); return out; }""")
    check("R5-03: a direct reply settles its request only with the right destination and the right request", n == [7, 7, 7, 7, 6], str(n))
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "station-agent-4101")
    # Shift activity.
    goto(page, "shift")
    t1 = page.evaluate("() => Object.fromEntries([...document.querySelectorAll('dl.tally [data-tally]')].map(d => [d.getAttribute('data-tally'), d.querySelector('dd').innerText]))")
    page.locator('button[data-shift="7 days"]').click()
    t7 = page.evaluate("() => Object.fromEntries([...document.querySelectorAll('dl.tally [data-tally]')].map(d => [d.getAttribute('data-tally'), d.querySelector('dd').innerText]))")
    page.locator('button[data-shift="8 hours"]').click()
    t0 = page.evaluate("() => { SFUmutate(d => { d.journal = null; }); return { t: Object.fromEntries([...document.querySelectorAll('dl.tally [data-tally]')].map(d => [d.getAttribute('data-tally'), d.querySelector('dd').innerText])), kinds: [...document.querySelectorAll('.log-list .lk')].map(e => e.textContent), text: document.getElementById('main').innerText }; }")
    check("Shift activity keeps turn, decision, completion and verified landing apart",
          set(t1) == {"turn", "decided", "completed", "landing"} and t1["landing"] == "not available" and t1["turn"].isdigit() and t1["completed"].isdigit() and t1["decided"].isdigit() and len({t1["turn"], t1["completed"]}) == 2, str(t1))
    check("Shift activity shows 'not available' where no dated source exists",
          t7["completed"] == t7["decided"] == "not available for all 7 days" and t0["t"]["completed"] == t0["t"]["decided"] == "not available" and t0["t"]["turn"].isdigit()
          and not any(k in ("Completed", "Decided") for k in t0["kinds"]) and "does not exist yet" in t0["text"], f"{t7} {t0['t']} {t0['kinds'][:4]}")
    page.evaluate("() => SFUsetState('normal')")
    # The period and the type filter survive a reload.
    goto(page, "shift")
    page.locator('button[data-shift="24 hours"]').click()
    page.locator('button[data-kind="reply"]').click()
    page.reload()
    settle(page)
    kept = page.evaluate("() => [...document.querySelectorAll('.chip[aria-pressed=true]')].map(b => b.getAttribute('data-shift') || b.getAttribute('data-kind'))")
    check("the period and the type filter of Shift activity survive a reload", kept == ["24 hours", "reply"], str(kept))
    page.locator('button[data-shift="8 hours"]').click()
    page.locator('button[data-kind="all"]').click()
    goto(page, "plant")


def closeout(page, vp, errors):
    """Checks of the close-out repair after review round 3."""
    w, h = vp
    phone = w <= 760
    # R7-02: no address with a user name in the invented data; such a text is withheld whole.
    bad = page.evaluate("""() => { const re = /[\\w.+-]+@[\\w-]+\\.[\\w.-]+|:\\/\\/[^\\/\\s@"]+@/; return ['normal', 'hundred', 'degraded', 'none', 'empty', 'stale', 'isolated'].filter(s => re.test(JSON.stringify(SFU.build(s)))); }""")
    held = page.evaluate("""() => { const d = { stations: [], needs: [], log: [], observed: {}, quota: [], a: { text: 'see https://deploy@files.example/x for the plan' }, b: { text: 'write to deploy@files.example' }, c: { text: 'the plan is on files.example' } };
      SFUproject(d); return [d.a.text, !!d.a.withheld, d.b.text, !!d.b.withheld, d.c.text, !!d.c.withheld]; }""")
    check("R7-02: no invented text carries an address with a user name, and such a text is withheld whole", not bad and held == ["", True, "", True, "the plan is on files.example", False], f"{bad} {held}")
    # R7-02: Plant shows the pair of labels and the age in its unanswered pairs, and no other identifier.
    for state in ("normal", "hundred"):
        page.evaluate("s => SFUsetState(s)", state)
        goto(page, "plant")
        rows = page.evaluate("() => { const d = document.querySelector('.plant-pairs details'); d.open = true; return [...d.querySelectorAll('li.pair')].map(r => r.innerText.replace(/\\s+/g, ' ').trim()); }")
        check("R7-02: an unanswered pair on Plant is two labels and an age, with no other identifier",
              len(rows) == 5 and all(re.fullmatch(r"REQUEST, NO REPLY YET (agent-\d+) → asked (agent-\d+|you) (\d+ (min|d)|\d+ h( \d\d)?)", x, re.I) for x in rows), f"{state} {w}: {rows}")
    # R7-02: summary and body are different texts; a body is shown only in a message that is opened on purpose.
    page.evaluate("() => SFUsetState('hundred')")
    same = page.evaluate("() => SFUdata().messages.filter(m => !m.withheld && (!m.body || m.body === m.text)).map(m => m.id)")
    leaks = []
    for frag in ("plant", "needs", "needs-n8", "capacity", "shift", "line-campaign:billing-export", "line-campaign:search-rework", "line-project:granite", "station-agent-4111", "station-agent-4101", "station-agent-4131", "station-agent-4165"):
        goto(page, frag)
        leaks += page.evaluate("f => { const html = document.documentElement.outerHTML; return SFUdata().messages.filter(m => m.body && html.includes(m.body)).map(m => f + ' ' + m.id); }", frag)
        close_dialog(page)
    check("R7-02: every message has a body that is not its summary, and no body is on a screen outside an opened message", not same and not leaks, f"{same} {leaks[:4]}")
    for frag in ("plant", "needs", "line-campaign:search-rework", "station-agent-4107"):
        goto(page, frag)
        leaks += page.evaluate("f => { const html = document.getElementById('main').outerHTML; return SFUdata().needs.filter(n => n.detail && html.includes(n.detail)).map(n => f + ' ' + n.id); }", frag)
    check("R7-02: the detail text of a row of Needs you is not on a screen outside its opened detail", not leaks, f"{leaks[:4]}")
    st = open_preview(page, "station-agent-4111", 'button[data-act="read"][data-arg="d-28"]', phone)
    page.evaluate("() => SFUmutate(d => { d.messages.find(m => m.id === 'd-24').body = null; })")
    st2 = open_preview(page, "station-agent-4111", 'button[data-act="read"][data-arg="d-24"]', phone)
    check("R7-02: the opened message shows its body, and a summary never stands in for a body",
          "the CSV file alone is enough" in st["text"] and "CSV first is fine" not in st["text"] and "The body is not in what the page has read" in st2["text"] and "Status of the writers" not in st2["text"], st2["text"][:200])
    # R12-R3-01: a question of the board has one way to answer.
    goto(page, "needs-n1")
    root = "#sheet" if phone else "#detail"
    d1 = page.evaluate("r => ({ acts: [...document.querySelectorAll(r + ' button[data-act]')].map(b => b.getAttribute('data-act')), text: document.querySelector(r).innerText })", root)
    close_dialog(page)
    goto(page, "needs-n14")
    d2 = page.evaluate("r => ({ acts: [...document.querySelectorAll(r + ' button[data-act]')].map(b => b.getAttribute('data-act')), text: document.querySelector(r).innerText })", root)
    close_dialog(page)
    goto(page, "needs-n2")
    d3 = page.evaluate("r => [...document.querySelectorAll(r + ' button[data-act]')].map(b => b.getAttribute('data-act'))", root)
    close_dialog(page)
    check("R12-R3-01: the detail of a board question has one way to answer, on the board",
          d1["acts"] == ["board"] and "Answer on the board." in d1["text"] and "no reply and no message to the agent" in d1["text"]
          and d2["acts"] == ["board"] and "Answer on the board at home." in d2["text"] and "gives no link" in d2["text"] and d3 == ["write"], f"{d1['acts']} {d2['acts']} {d3}")
    # R9-06: a failed context reader leaves no filled bar and no band that looks fresh.
    page.evaluate("() => { SFUsetState('normal'); SFUfail('windows'); }")
    seen = {}
    for frag in ("capacity", "line-campaign:search-rework", "station-agent-4107", "plant"):
        goto(page, frag)
        seen[frag] = page.evaluate("() => ({ fill: document.querySelectorAll('#main .ctxbar i, #main .gauge i, #main .band-row .q-bar i, #main .ctxbar.hot, #main .gauge.hot, #main .hotbar').length, red: document.querySelectorAll('#main .c-ctx .red, #main .hot-row .red, #main .big.red').length, text: document.getElementById('main').innerText })")
    cap = seen["capacity"]["text"].lower()
    check("R9-06: with the context reader failed, no bar is filled and no band looks fresh",
          all(v["fill"] == 0 and v["red"] == 0 for v in seen.values()) and "context of all agents: last good readings" in cap and " fresh ·" not in cap and "last known" in cap and "not fresh" in cap
          and "last good" in seen["line-campaign:search-rework"]["text"] and "not a fresh one" in seen["station-agent-4107"]["text"] and "reader failed at 14:05" in seen["station-agent-4107"]["text"], f"{ {k: (v['fill'], v['red']) for k, v in seen.items()} }")
    # R9-06: one source that fails or comes back does not change the value of another source.
    page.evaluate("() => { SFUsetState('normal'); SFUmutate(d => { d.tokens.total = 501; d.quota[0].windows[0].left = 61; d.stations.find(s => s.id === 'agent-4103').ctx.pct = 38; }); }")
    goto(page, "capacity")
    drift = []
    for k in SOURCES:
        for hook in ("SFUfail", "SFUrecover"):
            v = page.evaluate("([h, k]) => { window[h](k); const d = SFUdata(); return [d.tokens.total, d.quota[0].windows[0].left, d.stations.find(s => s.id === 'agent-4103').ctx.pct, document.querySelector('.tokens .big').innerText.split('\\n')[0].trim()]; }", [hook, k])
            if v[:3] != [501, 61, 38] or not v[3].startswith("501"):
                drift.append(f"{hook} {k}: {v}")
    check("R9-06: a source that fails or comes back does not change the value of another source (the token total stays 501)", not drift, str(drift[:3]))
    page.evaluate("() => SFUsetState('normal')")
    goto(page, "plant")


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
                    round2(page, vp, errors)
                    closeout(page, vp, errors)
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
