"""Exercise the Memories screen in Chromium against a disposable Swarm server.

Requires Python Playwright and its Chromium browser.
Run with python3 -B scripts/check_swarm_memories.py
"""

import argparse
import json
from pathlib import Path
import tempfile

from playwright.sync_api import expect, sync_playwright

from check_swarm_plant import REPO, ROOT, TOKEN, Seed, run, uid
from disposable_host import OwnedCluster

API = "/api/swarm/memories"
BODY = (
    "Orchard exports <em>UTC</em> dates.\n\n"
    "Keep the original time zone for display. Compare instants in UTC before "
    "grouping events into daily reports. This prevents the two occurrences of "
    "the same hour on a clock change from counting as one.\n\n"
    "Use the producer’s time zone in the CSV header. A local date without an "
    "offset is ambiguous.\n\n"
    "Check the %_marker & details field against the original example.\n"
    "https://example.invalid/" + "orchard/" * 40
)


def build(seed):
    binary = seed.directory / "cairn"
    seed.env["CAIRN_HOME"] = str(seed.directory / "state")
    run(["go", "build", "-o", binary, "./cmd/cairn"], env=seed.env, cwd=ROOT)
    run([binary, "migrate"], env=seed.env, cwd=ROOT)
    seed.sql("""CREATE ROLE plant_reader LOGIN;
        GRANT USAGE ON SCHEMA cairn TO plant_reader;
        GRANT SELECT ON ALL TABLES IN SCHEMA cairn, public TO plant_reader;""")
    seed.write_host_services()

    def save(body, kind="note", repo=REPO):
        draft = dict(
            kind=kind,
            claim_type="self",
            body=body,
            scope=dict(repo=repo, task_id="orchard", run_id="first"),
        )
        reply = run(
            [binary, "create"],
            env=seed.env,
            cwd=ROOT,
            input=json.dumps(dict(request_id=uid(), draft=draft)),
        )
        return json.loads(reply)["data"]["record_id"]

    for index in range(27):
        save(f"Older note {index} about export times")
    save("Orchard also exports ABmarker & details.")
    save("Orchard also exports %_marker & details.")
    selected = save(BODY, "decision")
    hidden = save("Withheld fixture " + "long line " * 100 + "password=synthetic")
    foreign = save("Withheld fixture in another collection", repo="fixture:other")
    return selected, hidden, foreign


def inspect_browser(browser, url, seed, ids, output):
    selected, hidden, foreign = ids
    page = browser.new_page(viewport={"width": 1360, "height": 900})
    errors, requests = [], []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.on("request", lambda req: requests.append(req.url))
    page.set_default_timeout(7000)
    memories = url + "/memories"
    page.goto(url)
    for width in (320, 390):
        page.set_viewport_size({"width": width, "height": 740})
        links = page.locator(".bottom a:visible")
        expect(links).to_have_count(6)
        assert links.evaluate_all(
            "links => links.every(a => a.scrollWidth <= a.clientWidth)"
        ), f"Plant navigation labels overflow their links at {width}px"
        if output:
            page.screenshot(path=output / f"plant-{width}.png")
        page.locator('.bottom a[href="/memories"]').click()
        expect(page).to_have_url(memories)
        page.go_back()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.set_viewport_size({"width": 1360, "height": 900})
    page.locator('header nav a[href="/memories"]').click()
    login = page.locator("#login input[name=token]")
    expect(login).to_be_visible()
    assert page.request.get(url + API).status == 401
    login.fill(TOKEN)
    login.press("Enter")
    rows = page.locator("#results button[data-id]")
    choice = rows.first
    search = page.locator("#memory-search")
    expect(choice).to_have_attribute("data-id", selected)
    if output:
        page.screenshot(path=output / "list.png")
    assert not any(API + "/detail" in path for path in requests)
    assert page.locator("#results em").count() == 0
    assert "Withheld fixture" not in page.content()
    withheld = page.request.get(url + API, params={"q": "Withheld fixture"})
    assert withheld.ok and withheld.json()["records"] == []
    for record in (hidden, foreign):
        assert (
            page.request.get(
                url + API + "/detail", params={"id": record, "version": "1"}
            ).status
            == 404
        )

    page.locator("#next").click()
    expect(page.locator("#previous")).to_be_enabled()
    expect(choice).not_to_have_attribute("data-id", selected)
    page.locator("#previous").click()
    expect(choice).to_have_attribute("data-id", selected)
    search.fill("%_MARKER & details")
    search.press("Enter")
    expect(rows).to_have_count(2)
    page.locator("#memory-kind").select_option("decision")
    expect(rows).to_have_count(1)
    expect(choice).to_have_attribute("data-id", selected)
    choice.press("Enter")
    body = page.locator("#body")
    expect(body).to_be_visible()
    assert body.text_content() == BODY and not body.locator("*").count()
    expect(page.locator("#metadata")).to_contain_text(selected)
    expect(page.locator("#index")).to_be_visible()
    assert page.url == memories
    assert page.evaluate("localStorage.length + sessionStorage.length") == 0
    if output:
        page.screenshot(path=output / "desktop.png")

    # Intercept only the clipboard, leaving the operator's clipboard untouched.
    page.evaluate(
        "navigator.clipboard.writeText = async text => { window.copied = text }"
    )
    page.locator("#copy-id").click()
    assert page.evaluate("window.copied") == selected
    page.locator("#back").click()
    expect(choice).to_be_focused()
    search.fill("No such orchard")
    page.locator("#search").click()
    expect(page.locator("#count")).to_have_text("No memories found")
    expect(rows).to_have_count(0)
    page.locator("#reset").click()
    expect(choice).to_have_attribute("data-id", selected)
    expect(search).to_have_value("")
    expect(page.locator("#memory-kind")).to_have_value("")
    search.fill(selected)
    search.press("Enter")
    expect(rows).to_have_count(1)
    choice.click()
    expect(body).to_be_visible()
    page.locator("#sign-out").click()
    expect(login).to_be_visible()
    assert page.request.get(url + API).status == 401
    expect(search).to_have_value("")
    assert selected not in page.content() and "Orchard exports" not in page.content()

    page.set_viewport_size({"width": 360, "height": 740})
    page.goto("about:blank")
    page.goto(memories + "#token=" + TOKEN)
    expect(choice).to_have_attribute("data-id", selected)
    assert page.url == memories
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    if output:
        page.screenshot(path=output / "mobile-list.png")
    choice.click()
    expect(body).to_be_visible()
    expect(page.locator("#index")).to_be_hidden()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    if output:
        page.screenshot(path=output / "mobile-detail.png")
    page.locator("#back").click()
    expect(choice).to_be_visible()
    # Change the note independently after the page has listed its old version.
    revised = "Orchard exports were updated."
    run(
        [seed.directory / "cairn", "revise"],
        env=seed.env,
        cwd=ROOT,
        input=json.dumps(
            dict(
                request_id=uid(),
                record_id=selected,
                expected_version=1,
                repo=REPO,
                body=revised,
            )
        ),
    )
    choice.click()
    expect(page.locator("#notice")).to_contain_text("no longer available")
    expect(body).to_be_hidden()
    page.locator("#refresh").click()
    expect(choice).to_contain_text(revised)
    choice.click()
    expect(body).to_have_text(revised)
    # An expired cookie must clear both the open detail and earlier results.
    page.context.clear_cookies()
    page.locator("#refresh").click()
    expect(login).to_be_visible()
    assert selected not in page.content() and "Orchard exports" not in page.content()
    # An already open tab receives only a hashchange when given the sign-in link.
    page.goto(memories + "#token=" + TOKEN)
    expect(choice).to_contain_text(revised)
    assert page.url == memories
    assert not errors, errors
    assert all(path.startswith(url + "/") for path in requests)
    page.close()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--output", type=Path, help="New directory for synthetic screenshots"
    )
    args = parser.parse_args()
    if args.output:
        args.output.mkdir(mode=0o700, parents=True)
    cache = Path.home() / ".cache"
    cache.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="memories-", dir=cache) as scratch:
        with OwnedCluster.start(Path(scratch) / "pg") as cluster:
            seed = Seed(cluster, Path(scratch), None)
            ids = build(seed)
            url = seed.start()
            try:
                with sync_playwright() as pw:
                    with pw.chromium.launch() as browser:
                        inspect_browser(browser, url, seed, ids, args.output)
            finally:
                (seed.directory / "stop").touch()
                if seed.host.wait(timeout=20):
                    raise RuntimeError((seed.directory / "host.log").read_text()[-800:])
    print("Swarm Memories browser checks passed")


if __name__ == "__main__":
    main()
