# Written by scripts/pin-packages.py for every release.
class Virtomir < Formula
  desc "Command-line client and MCP server of the VirtoMir virtualization panel"
  homepage "https://github.com/onurbaydas/VirtoMir"
  version "1.7.0"
  license "AGPL-3.0-or-later"

  on_macos do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.7.0/virtomir-cli_v1.7.0_darwin_arm64"
      sha256 "6b8628dfb7d817002bcf924f386ffe38c52a6fe8cc6caa2bba00177d21b6fb47"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.7.0/virtomir-cli_v1.7.0_darwin_amd64"
      sha256 "10845dbcc5559feb17afa607cf3c172c3a7639c875aa825ba4206614937b1734"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.7.0/virtomir-cli_v1.7.0_linux_arm64"
      sha256 "f09bfaf65ebc4cc69a7011541b7be2ae11fc930fdea90e5ba07b8c6a88da3247"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.7.0/virtomir-cli_v1.7.0_linux_amd64"
      sha256 "799a871027c640e931361ff2a7b018f818f4ebe44a322e50201069b498d761d8"
    end
  end

  def install
    bin.install Dir["virtomir-cli_*"].first => "virtomir"
    chmod 0755, bin/"virtomir"
    generate_completions_from_executable(bin/"virtomir", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/virtomir version")
  end
end
