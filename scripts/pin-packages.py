#!/usr/bin/env python3
"""Writes the package definitions of the command-line client for one release:
Homebrew (Formula/), Scoop (bucket/), winget (packaging/winget/), Nix (packaging/nix/) and the
entry of the MCP registry (packaging/mcp/server.json).

    scripts/pin-packages.py v1.6.0 DIR

DIR holds the release's virtomir-cli_*.sha256 files. The release workflow runs this.
"""

import json
import pathlib
import re
import sys

REPO = "https://github.com/onurbaydas/VirtoMir"
ABOUT = "Command-line client and MCP server of VirtoMir, a web panel for KVM, other hypervisors and servers"
ROOT = pathlib.Path(__file__).resolve().parent.parent


def main() -> None:
    if len(sys.argv) != 3 or not re.fullmatch(r"v\d+\.\d+\.\d+", sys.argv[1]):
        sys.exit(__doc__)
    tag, files = sys.argv[1], pathlib.Path(sys.argv[2])
    version = tag[1:]

    def name(target: str) -> str:
        return f"virtomir-cli_{tag}_{target}" + (".exe" if target.startswith("windows") else "")

    def url(target: str) -> str:
        return f"{REPO}/releases/download/{tag}/{name(target)}"

    def sha(target: str) -> str:
        words = (files / f"{name(target)}.sha256").read_text().split()
        if not words or not re.fullmatch(r"[0-9a-f]{64}", words[0]):
            sys.exit(f"{name(target)}.sha256 holds no checksum")
        return words[0]

    def write(path: str, text: str) -> None:
        p = ROOT / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
        print(path)

    def ruby(target: str) -> str:
        return f'      url "{url(target)}"\n      sha256 "{sha(target)}"\n'

    write("Formula/virtomir.rb", f'''# Written by scripts/pin-packages.py for every release.
class Virtomir < Formula
  desc "Command-line client and MCP server of the VirtoMir virtualization panel"
  homepage "{REPO}"
  version "{version}"
  license "AGPL-3.0-or-later"

  on_macos do
    on_arm do
{ruby("darwin_arm64")}    end
    on_intel do
{ruby("darwin_amd64")}    end
  end

  on_linux do
    on_arm do
{ruby("linux_arm64")}    end
    on_intel do
{ruby("linux_amd64")}    end
  end

  def install
    bin.install Dir["virtomir-cli_*"].first => "virtomir"
    chmod 0755, bin/"virtomir"
    generate_completions_from_executable(bin/"virtomir", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{{bin}}/virtomir version")
  end
end
''')

    win = "windows_amd64"
    write("bucket/virtomir.json", json.dumps({
        "version": version,
        "description": ABOUT,
        "homepage": REPO,
        "license": "AGPL-3.0-or-later",
        "architecture": {"64bit": {"url": url(win) + "#/virtomir.exe", "hash": sha(win)}},
        "bin": "virtomir.exe",
        "checkver": "github",
        "autoupdate": {"architecture": {"64bit": {
            "url": f"{REPO}/releases/download/v$version/virtomir-cli_v$version_{win}.exe#/virtomir.exe",
            "hash": {"url": f"{REPO}/releases/download/v$version/virtomir-cli_v$version_{win}.exe.sha256"},
        }}},
    }, indent=4) + "\n")

    winget = "packaging/winget/onurbaydas.VirtoMir"
    schema = "# yaml-language-server: $schema=https://aka.ms/winget-manifest.{}.1.10.0.schema.json\n"
    head = f"PackageIdentifier: onurbaydas.VirtoMir\nPackageVersion: {version}\n"
    foot = "ManifestType: {}\nManifestVersion: 1.10.0\n"
    write(winget + ".yaml", schema.format("version") + head + "DefaultLocale: en-US\n" + foot.format("version"))
    write(winget + ".installer.yaml", schema.format("installer") + head + f"""InstallerType: portable
Commands:
- virtomir
Installers:
- Architecture: x64
  InstallerUrl: {url(win)}
  InstallerSha256: {sha(win).upper()}
""" + foot.format("installer"))
    write(winget + ".locale.en-US.yaml", schema.format("defaultLocale") + head + f"""PackageLocale: en-US
Publisher: onurbaydas
PublisherUrl: https://github.com/onurbaydas
PublisherSupportUrl: {REPO}/issues
PackageName: VirtoMir
PackageUrl: {REPO}
License: AGPL-3.0-or-later
LicenseUrl: {REPO}/blob/main/LICENSE
ShortDescription: {ABOUT}
Moniker: virtomir
Tags:
- cli
- kvm
- libvirt
- mcp
- proxmox
- virtualization
ReleaseNotesUrl: {REPO}/releases/tag/{tag}
""" + foot.format("defaultLocale"))

    systems = {"x86_64-linux": "linux_amd64", "aarch64-linux": "linux_arm64", "x86_64-darwin": "darwin_amd64", "aarch64-darwin": "darwin_arm64"}
    write("packaging/nix/release.json", json.dumps({
        "version": version,
        "systems": {s: {"url": url(t), "sha256": sha(t)} for s, t in systems.items()},
    }, indent=2) + "\n")

    server = ROOT / "packaging/mcp/server.json"
    entry = json.loads(server.read_text())
    entry["version"] = version
    for p in entry["packages"]:
        if p["registryType"] == "oci":
            p["identifier"] = p["identifier"].rsplit(":", 1)[0] + ":" + version
    write("packaging/mcp/server.json", json.dumps(entry, indent=2, ensure_ascii=False) + "\n")


main()
