# Written by scripts/pin-packages.py for every release.
class Virtomir < Formula
  desc "Command-line client and MCP server of the VirtoMir virtualization panel"
  homepage "https://github.com/onurbaydas/VirtoMir"
  version "1.6.0"
  license "AGPL-3.0-or-later"

  on_macos do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.6.0/virtomir-cli_v1.6.0_darwin_arm64"
      sha256 "71ee48e4a8935704b452ed0e1e52d72039f9a5b260f07e62d0d9b6483d9bcb4f"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.6.0/virtomir-cli_v1.6.0_darwin_amd64"
      sha256 "ac1bf111aea9aaaff055d19f64fefab8545d1324d3b302231192a2421c1c4d23"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.6.0/virtomir-cli_v1.6.0_linux_arm64"
      sha256 "8d4f8390b70a3bfd2cc938cbac7b34dfd82d64e8f9d6945025d7215c0d649f4a"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.6.0/virtomir-cli_v1.6.0_linux_amd64"
      sha256 "d4de7e87d879721bb701914d6cc41e17851b4a1c116fd7b6f547e9ebe8a0be3c"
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
