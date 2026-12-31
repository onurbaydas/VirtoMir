# Written by scripts/pin-packages.py for every release.
class Virtomir < Formula
  desc "Command-line client and MCP server of the VirtoMir virtualization panel"
  homepage "https://github.com/onurbaydas/VirtoMir"
  version "1.5.0"
  license "AGPL-3.0-or-later"

  on_macos do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.5.0/virtomir-cli_v1.5.0_darwin_arm64"
      sha256 "29b0e04c1933a8258e23f01142c4b304d1672ab9cfa86da1b8a13d810209811d"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.5.0/virtomir-cli_v1.5.0_darwin_amd64"
      sha256 "a81d56122c0dd461a994a054a462caaa320fda4488bcb3d058ef0137a5e00311"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.5.0/virtomir-cli_v1.5.0_linux_arm64"
      sha256 "c2decd504165bf3f65f680f1f6c88647c08baceba184e2b2234115dfee27b7d9"
    end
    on_intel do
      url "https://github.com/onurbaydas/VirtoMir/releases/download/v1.5.0/virtomir-cli_v1.5.0_linux_amd64"
      sha256 "085578c2714b7e2b883e75a4b2f90586c5771e20316fd49bc220cb307eb094a7"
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
