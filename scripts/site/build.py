#!/usr/bin/env python3
"""Builds the project's website (GitHub Pages) from README, docs/ and the demo's screenshots.

    scripts/site/build.py OUT [--url https://onurbaydas.github.io/VirtoMir]

OUT may already hold the package repositories and the demo: only the files of the website are
written. Made are index.html, docs/ (every page of docs/ with a search), compare/, llms.txt and
llms-full.txt (the same content as plain text), sitemap.xml and the pictures the pages use.
Needs Python with the "markdown" package (scripts/site/requirements.txt).
"""

import argparse
import html
import json
import pathlib
import re
import shutil
import subprocess

import markdown

ROOT = pathlib.Path(__file__).resolve().parent.parent.parent
REPO = "https://github.com/onurbaydas/VirtoMir"
ABOUT = ("VirtoMir is a web control panel for KVM, QEMU and libvirt that installs on the Linux you already run. "
         "One package, no database, no agents. It also manages Proxmox VE and other platforms, containers and the operating systems of servers.")

# Pages in the order of the menu: file under docs/, title in the menu, what it is for.
PAGES = [
    ("Start", [
        ("features.md", "All features", "Everything VirtoMir does, in one list"),
        ("verified.md", "Verified on", "Systems VirtoMir was run on, and the tests, signatures and rules behind every release"),
        ("try-in-a-vm.md", "Try it in a VM", "A throwaway host with VirtoMir inside, with one command"),
        ("cli.md", "Command line", "The virtomir client: install, connect, use in scripts"),
        ("mcp.md", "AI assistants (MCP)", "Let an assistant look at your machines and servers, read-only unless you allow more"),
    ]),
    ("Guides", [
        ("servers.md", "Operating systems", "Services, updates, disks, users and more inside hosts, machines and servers"),
        ("approvals.md", "Approvals", "A second person for powerful actions, and rights that end by themselves"),
        ("connections.md", "Connections", "Private networks between servers, phones, published sites and servers behind NAT"),
        ("storage-rules.md", "Storage rules and encrypted disks", "Rules for disks, moves between tiers, and disks encrypted with your own keys"),
        ("moving.md", "Move or copy a machine", "Hosts, clouds and other platforms, with what each costs"),
        ("clouds.md", "Public clouds", "AWS, Azure, Google Cloud and Oracle Cloud"),
        ("diagnose.md", "Why is it slow?", "Causes of slowness, incidents and what happens if something fails"),
        ("attestation.md", "What hosts started", "Hosts prove with their TPM what they booted, confidential machines with their processor"),
        ("standards.md", "KVKK, ISO 27001, PCI DSS", "What a host can show an auditor, and what is left to you"),
        ("two-sites.md", "Two sites", "Hosts in two buildings: votes, witness, and what happens if one is lost"),
        ("cloud-standby.md", "Cloud standby", "Copies ready in a cloud, and extra machines when a host is busy"),
        ("containers-elsewhere.md", "Containers elsewhere", "Docker over TLS, Kubernetes, Cloud Run, ECS and registries"),
        ("desktops.md", "Desktops", "Pools of desktops from a template, opened in the browser"),
        ("gpu-work.md", "Models and GPU jobs", "Language models on your own hardware, and jobs that wait for a card"),
        ("energy.md", "Electricity", "Watts, cost and CO2 of hosts and machines"),
        ("host-health.md", "Host health", "Failing hardware, emptying a host, application checks"),
        ("go-back-in-time.md", "Going back in time", "Keep what a machine writes and get its disks as they were at any moment"),
        ("traffic.md", "Traffic between machines", "Who talks to whom, proposed firewall rules, segments and why something does not get through"),
        ("instant.md", "Machines from backups", "Start from a backup, prove backups and notice encrypted ones"),
        ("workflows.md", "Workflows", "Steps in order, started by hand, at a time, by an alert or by another system"),
        ("gitops.md", "Machines from Git", "YAML files in a Git repository say what machines there are; what differs is shown or applied"),
        ("environments.md", "Environments", "Copies of several machines at once, copies for branches, changes tried first"),
        ("customers.md", "Customers and invoices", "Metering, price lists, invoices, credit notes and budgets"),
        ("wifi-bridge.md", "Bridge to Wi-Fi", "How machines get addresses of a wireless network"),
        ("image-catalog.md", "Image catalogue", "Cloud images and your own entries"),
        ("platforms.md", "Below other platforms", "VirtoMir under Terraform, Morpheus, ManageIQ, Foreman and others"),
    ]),
    ("Backups", [
        ("backup-products.md", "With other backup software", "Which products can back up VirtoMir machines, and how"),
        ("backup-api.md", "Backup API", "Changed blocks and disks over NBD and HTTP"),
        ("machine-archive.md", "Machine archive", "The format of a whole machine as one file"),
    ]),
    ("Compare", [
        ("compare/proxmox-ve.md", "Proxmox VE", "Which one for which server"),
        ("compare/cockpit.md", "Cockpit", "VirtoMir and Cockpit Machines"),
        ("compare/virt-manager.md", "virt-manager", "Browser and desktop"),
    ]),
]

CSS = (pathlib.Path(__file__).parent / "site.css").read_text()


def out_name(doc: str) -> str:
    """Where a page of docs/ goes: compare/x.md to compare/x.html, x.md to docs/x.html."""
    doc = doc.removesuffix(".md") + ".html"
    return doc if doc.startswith("compare/") else "docs/" + doc


KNOWN = {doc: out_name(doc) for _, pages in PAGES for doc, _, _ in pages}


def relink(target: str, doc: str, up: str) -> str:
    """Turns a link as GitHub reads it in docs/<doc> into one of the website."""
    if re.match(r"[a-z]+:|#", target):
        return target
    path, _, anchor = target.partition("#")
    full = (ROOT / "docs" / doc).parent.joinpath(path).resolve()
    if not full.is_relative_to(ROOT) or not full.exists():
        raise SystemExit(f"docs/{doc} links to {target}, which does not exist")
    rel = full.relative_to(ROOT).as_posix()
    anchor = "#" + anchor if anchor else ""
    if rel.removeprefix("docs/") in KNOWN and rel.startswith("docs/"):
        return up + KNOWN[rel.removeprefix("docs/")] + anchor
    kind = "tree" if full.is_dir() else "blob"
    return f"{REPO}/{kind}/main/{rel}{anchor}"


def github_slug(text: str, _sep: str) -> str:
    return re.sub(r"[^\w\- ]", "", text.lower()).strip().replace(" ", "-")


def plain(body: str) -> str:
    return re.sub(r"\s+", " ", html.unescape(re.sub(r"<[^>]+>", " ", body))).strip()


def words(inline: str) -> str:
    return html.unescape(re.sub(r"<[^>]+>", "", inline)).strip()


def menu(up: str, here: str) -> str:
    parts = []
    for group, pages in PAGES:
        links = "".join(
            f'<li><a href="{up}{KNOWN[d]}"{" aria-current=page" if d == here else ""}>{html.escape(t)}</a></li>' for d, t, _ in pages)
        parts.append(f"<h2>{group}</h2><ul>{links}</ul>")
    return "".join(parts)


def page(url: str, path: str, title: str, about: str, body: str, *, wide: bool = False, extra: str = "") -> str:
    up = "../" * path.count("/")
    canonical = url + "/" + ("" if path == "index.html" else path)
    e = html.escape
    return f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{e(title)}</title>
<meta name="description" content="{e(about)}">
<link rel="canonical" href="{canonical}">
<link rel="icon" href="{up}img/logo.svg" type="image/svg+xml">
<link rel="alternate" type="text/plain" href="{up}llms.txt" title="This site as plain text">
<meta property="og:type" content="website"><meta property="og:title" content="{e(title)}"><meta property="og:description" content="{e(about)}">
<meta property="og:url" content="{canonical}"><meta property="og:image" content="{url}/img/social-preview.png"><meta name="twitter:card" content="summary_large_image">
<link rel="stylesheet" href="{up}site.css">{extra}</head>
<body><a class="skip" href="#main">Skip to the text</a>
<header><a class="brand" href="{up}index.html"><img src="{up}img/logo.svg" alt="" width="28" height="28">VirtoMir</a>
<nav aria-label="Site"><a href="{up}docs/index.html">Docs</a><a href="{up}demo/">Demo</a><a href="{REPO}">GitHub</a></nav></header>
<main id="main"{' class="wide"' if wide else ''}>{body}</main>
<footer><p>VirtoMir is free software under the AGPL-3.0. <a href="{REPO}/issues">Report a problem</a> · <a href="{REPO}/security/policy">Security</a> · <a href="{up}llms.txt">Plain text</a></p></footer>
</body></html>
"""


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("out", type=pathlib.Path)
    p.add_argument("--url", default="https://onurbaydas.github.io/VirtoMir")
    a = p.parse_args()
    out, url = a.out, a.url.rstrip("/")

    on_disk = {f.relative_to(ROOT / "docs").as_posix() for f in [*(ROOT / "docs").glob("*.md"), *(ROOT / "docs/compare").glob("*.md")]}
    if missing := on_disk ^ set(KNOWN):
        raise SystemExit("PAGES in scripts/site/build.py and docs/ differ: " + ", ".join(sorted(missing)))

    for d in ("docs", "compare", "img"):
        shutil.rmtree(out / d, ignore_errors=True)
        (out / d).mkdir(parents=True)
    (out / "site.css").write_text(CSS)
    for f in ("brand/logo.svg", "brand/logo-512.png", "brand/social-preview.png", "screenshots/tour.gif"):
        shutil.copy(ROOT / "docs" / f, out / "img")
    shots = ["machine-performance", "timeline", "storage", "backups", "ha", "new-machine"]
    for s in shots:
        shutil.copy(ROOT / f"docs/screenshots/{s}.png", out / "img")

    index, full, urls = [], [f"# VirtoMir\n\n{ABOUT}\n"], ["", "docs/index.html"]
    for group, pages in PAGES:
        for doc, title, about in pages:
            text = (ROOT / "docs" / doc).read_text()
            path = KNOWN[doc]
            up = "../"
            text = re.sub(r"(\]\()([^)\s]+)(\))", lambda m: m[1] + relink(m[2], doc, up) + m[3], text)
            md = markdown.Markdown(extensions=["tables", "fenced_code", "toc", "sane_lists"], tab_length=2,
                                   extension_configs={"toc": {"slugify": github_slug}})
            body = md.convert(text).replace("<table>", '<div class="table"><table>').replace("</table>", "</table></div>")
            heading = words(re.search(r"<h1[^>]*>(.*?)</h1>", body, re.S)[1])
            toc = "".join(f'<li><a href="#{t["id"]}">{html.escape(html.unescape(t["name"]))}</a></li>'
                          for top in md.toc_tokens for t in top["children"])
            side = f'<aside><nav aria-label="Documentation">{menu(up, doc)}</nav></aside>'
            here = f'<nav class="toc" aria-label="On this page"><strong>On this page</strong><ul>{toc}</ul></nav>' if toc.count("<li>") > 2 else ""
            body = body.replace("</h1>", "</h1>" + here, 1)
            edit = f'<p class="edit"><a href="{REPO}/edit/main/docs/{doc}">Improve this page on GitHub</a></p>'
            (out / path).write_text(page(url, path, f"{heading} · VirtoMir", about + ".", f'<div class="doc">{side}<article>{body}{edit}</article></div>', wide=True))
            sections = re.split(r"<h[23] id=\"([^\"]+)\">(.*?)</h[23]>", body, flags=re.S)
            index.append({"u": path, "t": heading, "x": plain(sections[0])[:4000]})
            for i in range(1, len(sections), 3):
                index.append({"u": f"{path}#{sections[i]}", "t": f"{heading}: {words(sections[i + 1])}", "x": plain(sections[i + 2])[:4000]})
            full.append(f"\n\n---\n\nSource: {url}/{path}\n\n" + (ROOT / "docs" / doc).read_text())
            urls.append(path)

    cards = "".join(
        f"<section><h2>{g}</h2><ul>" + "".join(f'<li><a href="../{KNOWN[d]}">{html.escape(t)}</a><br><small>{html.escape(x)}</small></li>' for d, t, x in ps) + "</ul></section>"
        for g, ps in PAGES)
    (out / "docs/search.json").write_text(json.dumps(index, ensure_ascii=False, separators=(",", ":")))
    (out / "docs/search.js").write_text((pathlib.Path(__file__).parent / "search.js").read_text())
    (out / "docs/index.html").write_text(page(url, "docs/index.html", "Documentation · VirtoMir", "Guides, reference and comparisons for VirtoMir.", f"""
<h1>Documentation</h1>
<form role="search" class="search"><label for="q">Search the documentation</label><input id="q" type="search" autocomplete="off" placeholder="backup, wi-fi, token …"></form>
<ol id="hits" aria-live="polite"></ol>
<div class="cards">{cards}</div>""", extra='<script defer src="search.js"></script>'))

    landing = (pathlib.Path(__file__).parent / "index.html").read_text()
    data = {"@context": "https://schema.org", "@type": "SoftwareApplication", "name": "VirtoMir", "description": ABOUT, "applicationCategory": "Virtualization",
            "operatingSystem": "Linux", "url": url + "/", "image": url + "/img/social-preview.png", "license": "https://www.gnu.org/licenses/agpl-3.0.html",
            "downloadUrl": REPO + "/releases/latest", "sameAs": [REPO], "offers": {"@type": "Offer", "price": "0", "priceCurrency": "USD"}}
    (out / "index.html").write_text(page(url, "index.html", "VirtoMir: a web panel for KVM and libvirt on the Linux you already run", ABOUT,
                                         landing.replace("{URL}", url).replace("{REPO}", REPO), wide=True,
                                         extra=f'<script type="application/ld+json">{json.dumps(data)}</script>'))

    lines = ["# VirtoMir", "", f"> {ABOUT}", "",
             f"Source code, releases and issues: {REPO}. License: AGPL-3.0. Try it without installing: {url}/demo/",
             f"In production on bare metal; over 1,600 automated tests with race detection and CodeQL on every change; signed releases. What it is verified on: {url}/docs/verified.html",
             "Install on Debian or Ubuntu with the signed apt repository, on Fedora, RHEL or openSUSE with dnf or Copr; the commands are on the start page.", ""]
    for group, pages in PAGES:
        lines += [f"## {group}", ""] + [f"- [{t}]({url}/{KNOWN[d]}): {x}" for d, t, x in pages] + [""]
    lines += ["## Machine-readable", "", f"- [Everything above as one file]({url}/llms-full.txt)",
              f"- [MCP server]({url}/docs/mcp.html): `virtomir mcp`, from version 1.6; read-only by default",
              "- REST API: every installation serves its OpenAPI description at /api/v1/openapi.json",
              "- [Terraform provider](https://registry.terraform.io/providers/onurbaydas/virtomir/latest)", ""]
    (out / "llms.txt").write_text("\n".join(lines))
    (out / "llms-full.txt").write_text("".join(full))

    def changed(path: str) -> str:
        src = {v: "docs/" + k for k, v in KNOWN.items()}.get(path, "README.md")
        return subprocess.run(["git", "log", "-1", "--format=%cs", "--", src], cwd=ROOT, capture_output=True, text=True).stdout.strip()
    entries = "".join(f"<url><loc>{url}/{u}</loc>{f'<lastmod>{d}</lastmod>' if (d := changed(u)) else ''}</url>\n" for u in [*urls, "demo/"])
    (out / "sitemap.xml").write_text(f'<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n{entries}</urlset>\n')
    (out / ".nojekyll").touch()
    print(f"{len(urls)} pages, {len(index)} sections to search")


main()
