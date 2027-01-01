<p align="center"><img src="../brand/logo.svg" alt="VirtoMir logo" width="112" height="112"></p>

<h1 align="center">VirtoMir</h1>

<p align="center"><strong>A Detailed Control Deck for Virtual Environments.</strong><br>
KVM / QEMU / libvirt için modern bir web kontrol paneli; zaten kullandığın Linux'a kurulur.</p>

<p align="center">
<a href="../../README.md">English</a> ·
Türkçe ·
<a href="README.de.md">Deutsch</a> ·
<a href="README.fr.md">Français</a> ·
<a href="README.es.md">Español</a> ·
<a href="README.pt-BR.md">Português</a> ·
<a href="README.it.md">Italiano</a> ·
<a href="README.pl.md">Polski</a> ·
<a href="README.nl.md">Nederlands</a> ·
<a href="README.ru.md">Русский</a> ·
<a href="README.uk.md">Українська</a> ·
<a href="README.zh-CN.md">简体中文</a> ·
<a href="README.zh-TW.md">繁體中文</a> ·
<a href="README.ja.md">日本語</a> ·
<a href="README.ko.md">한국어</a> ·
<a href="README.ar.md">العربية</a>
</p>

<p align="center">
  <a href="https://github.com/onurbaydas/VirtoMir/releases/latest"><img src="https://img.shields.io/github/v/release/onurbaydas/VirtoMir?style=flat&color=e8b931&label=release" alt="release"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/actions/workflows/ci.yml"><img src="https://github.com/onurbaydas/VirtoMir/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="../../LICENSE"><img src="https://img.shields.io/badge/License-AGPL_3.0-blue.svg" alt="AGPL-3.0"></a>
  <img src="https://img.shields.io/badge/Linux-amd64%20%C2%B7%20arm64-333?logo=linux&logoColor=white" alt="Linux amd64 · arm64">
  <a href="https://scorecard.dev/viewer/?uri=github.com/onurbaydas/VirtoMir"><img src="https://api.scorecard.dev/projects/github.com/onurbaydas/VirtoMir/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://www.bestpractices.dev/projects/16980"><img src="https://www.bestpractices.dev/projects/16980/badge" alt="OpenSSF Best Practices"></a>
  <a href="https://registry.terraform.io/providers/onurbaydas/virtomir/latest"><img src="https://img.shields.io/badge/Terraform_Registry-onurbaydas%2Fvirtomir-7B42BC?logo=terraform&logoColor=white" alt="Terraform Registry"></a>
  <a href="https://search.opentofu.org/provider/onurbaydas/virtomir/latest"><img src="https://img.shields.io/badge/OpenTofu_Registry-onurbaydas%2Fvirtomir-FFDA18?logo=opentofu&logoColor=black" alt="OpenTofu Registry"></a>
</p>

<p align="center">
  <a href="https://github.com/onurbaydas/VirtoMir/stargazers"><img src="https://img.shields.io/github/stars/onurbaydas/VirtoMir?style=social" alt="Star"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/fork"><img src="https://img.shields.io/github/forks/onurbaydas/VirtoMir?style=social" alt="Fork"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/subscription"><img src="https://img.shields.io/github/watchers/onurbaydas/VirtoMir?style=social" alt="Watch"></a>
</p>

<p align="center">
  <a href="https://onurbaydas.github.io/VirtoMir/demo/"><b>▶ Canlı demo</b></a> ·
  <a href="#install">Kurulum</a> ·
  <a href="../try-in-a-vm.md">Bir VM'de dene</a> ·
  <a href="../features.md">Tüm özellikler</a> ·
  <a href="#contribute">Katkıda bulun</a> ·
  <a href="https://github.com/onurbaydas/VirtoMir/discussions">Tartışmalar</a>
</p>

<table align="center">
<tr><td align="center"><h3>1</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>90+</h3></td><td align="center"><h3>16</h3></td><td align="center"><h3>1 s</h3></td></tr>
<tr><td align="center"><sub>ikili, arayüz içinde</sub></td><td align="center"><sub>veritabanı</sub></td><td align="center"><sub>VM'lerinde ajan</sub></td><td align="center"><sub>özellik</sub></td><td align="center"><sub>README dili</sub></td><td align="center"><sub>canlı grafikler</sub></td></tr>
</table>

> Bu çeviri topluluk tarafından sürdürülür ve [İngilizce README](../../README.md)'nin gerisinde kalabilir.

<p align="center"><img src="../screenshots/tour.gif" alt="VirtoMir" width="100%"></p>

VirtoMir aynı anda iki şey olmaya çalışır:

- **Zahmetsiz.** Sanallaştırmayı pek bilmeden bir VM oluşturup çalıştırırsın.
- **Korkutucu derecede ayrıntılı.** libvirt'in her ayarına ulaşılabilir, değiştirilebilir ve evet, bozulabilir.

Web arayüzü içine gömülü tek bir ikili dosyadır: ayrı bir dağıtım, veritabanı ya da makinelerinin içinde ajan yok. KVM çalışan bir hosta kur, `https://127.0.0.1:8420/` adresini aç ve Linux hesabınla giriş yap.

> **Durum: 1.6.0.** Ubuntu 26.04 ve Fedora 44 üzerinde, tek host ve küçük cluster'larda test edildi. Ayrıca çıplak donanım üzerinde bir Ubuntu 22.04 sunucusunda (libvirt 8.0, QEMU 6.2, bond'lanmış ağ kartları) dört production makinesiyle canlı ortamda çalışıyor. Yüksek erişilebilirlik henüz gerçek BMC donanımında denenmedi, VMware içe aktarma deneyseldir. 1.4'ten beri diğer platformların sunucularını da yönetiyor: Proxmox VE, XCP-ng ve düz KVM host'ları gerçek sunucularda denendi; VMware, Hyper-V, oVirt, Nutanix ve OpenStack deneyseldir. 1.5'ten beri sunucuların içini de yönetiyor (beta): servisler, güncellemeler, diskler, konteynerler ve daha fazlası, [altı Linux dağıtımında ve Windows'ta denendi](../servers.md). 1.6 ile gelen ve deneysel olanlar: genel bulutlardaki makineler, sunucular arası özel ağlar ve yayınlanan siteler, doğrudan yedekten çalışan makineler ve geçmişteki herhangi bir ana dönüş. 1.7 ile gelen ve deneysel olanlar: host'un GPU'larında dil modelleri ve iş kuyruğu, masaüstü havuzları, ikinci site olarak bulut ve başka bir host'ta belleğiyle birlikte kaldığı yerden devam eden makineler. Üretimde güvenmeden önce test et ve neyin bozulduğunu [#1](https://github.com/onurbaydas/VirtoMir/issues/1)'de anlat.

> [!TIP]
> **Gidişatı beğendin mi? Bir ⭐ ver.** VirtoMir'i tek bir kişi geliştiriyor: başkaları onu yıldızlar sayesinde buluyor ve proje yıldızlarla ayakta kalıyor. Yeni sürümlerden haberdar olmak için **Watch → Custom → Releases**'e tıkla.

> [!NOTE]
> **Denedin mi? 30 saniyede anlat. (hesap gerekmez)** [Hızlı geri bildirim formunu aç](https://tally.so/r/db904z), 😀 😐 😞 ya da 💡 seç, istersen bir cümle ekle. VirtoMir'in içinde kenar çubuğunun altındaki 💬 düğmesi aynı formu sürüm bilgilerin doldurulmuş olarak açar. GitHub hesabın varsa [issue formu](https://github.com/onurbaydas/VirtoMir/issues/new?template=quick_feedback.yml) da olur.

## 30 saniyede dene

| | |
|---|---|
| **Sadece bak** | [Çevrimiçi demoya](https://onurbaydas.github.io/VirtoMir/demo/) tıkla: uydurma hostlar, kurulacak bir şey yok. |
| **Tek kullanımlık host** | Tek komutla içinde VirtoMir olan bir test VM'i: [Sunucularına dokunmadan VirtoMir'i dene](../try-in-a-vm.md). |
| **Debian / Ubuntu** | `sudo apt install ./virtomir_1.6.0_amd64.deb` — [son sürüm](https://github.com/onurbaydas/VirtoMir/releases/latest) |
| **Fedora / RHEL** | `sudo dnf install ./virtomir-1.6.0-1.x86_64.rpm` — [son sürüm](https://github.com/onurbaydas/VirtoMir/releases/latest) |
| **Fedora / RHEL / openSUSE (Copr)** | `sudo dnf copr enable onurbaydas/virtomir && sudo dnf install virtomir` — [Fedora Copr](https://copr.fedorainfracloud.org/coprs/onurbaydas/virtomir/) |

Paket eksikse libvirt ve QEMU/KVM'i kendisi kurar ve servisi `127.0.0.1:8420` üzerinde başlatır. Güvenlik duvarına ve ağlarına dokunmaz.

## Neden VirtoMir?

| | **VirtoMir** | Cockpit Machines | virt-manager | Proxmox VE |
|---|:---:|:---:|:---:|:---:|
| Zaten kullandığın Linux'a kurulur | ✅ | ✅ | ✅ | ❌ kendisi işletim sistemi |
| Tarayıcıda çalışır | ✅ | ✅ | ❌ masaüstü uygulaması | ✅ |
| libvirt'in her ayarı, kaydetmeden önce XML farkıyla | ✅ | ➖ temel ayarlar | ✅ | ➖ libvirt değil |
| Her değişikliğin geçmişi, tek tıkla geri alma | ✅ | ❌ | ❌ | ❌ |
| Canlı grafikler ve 30 günlük geçmiş hazır gelir | ✅ | ➖ | ❌ | ✅ |
| Snapshot, zamanlanmış yedek, uzak kopya | ✅ | ➖ snapshot | ➖ snapshot | ✅ |
| Birden çok host, canlı taşıma, yüksek erişilebilirlik | ✅ | ➖ taşıma | ➖ taşıma | ✅ |

VirtoMir ortada durur: Cockpit kadar kolay, ham libvirt XML'i kadar eksiksiz.

## Öne çıkanlar

<table>
<tr>
<td width="50%" valign="top">
<h3>🖥️ Makineler, derinlemesine</h3>
Yalnızca her makinenin ihtiyacını soran bir sihirbaz (ISO, cloud-init'li cloud imajı ya da mevcut bir disk) ve arkasında libvirt'in her ayarı: CPU topolojisi ve pinning, huge pages, NUMA, PCI/USB passthrough, vGPU, TPM, Secure Boot, VNC ya da SPICE ile tarayıcıda konsol.
<br><br><img src="../screenshots/machine-performance.png" alt="Makineler, derinlemesine">
</td>
<td width="50%" valign="top">
<h3>🕰️ Ne değişti, ne zaman</h3>
Bir makine tanımının her sürümü saklanır, <code>virsh</code> ile yapılan değişiklikler de. Zaman çizelgesi yaşam döngüsü olaylarını, değişiklikleri, snapshot'ları, yedekleri ve alarmları tek listede gösterir: "dün çalışıyordu" sorusunun cevabı.
<br><br><img src="../screenshots/timeline.png" alt="Ne değişti, ne zaman">
</td>
</tr>
<tr>
<td valign="top">
<h3>💾 Depolama ve ağlar</h3>
Dizin, LVM, ZFS, btrfs, NFS, iSCSI ve Ceph havuzları; ağdaki NFS, SMB ve iSCSI hedefleri bulunur ve tek tıkla bağlanır. NAT, köprü (Wi-Fi'da da), VLAN ve VXLAN ağları; bağlantıyı kaybedersen kendini geri alan host ağ değişiklikleri.
<br><br><img src="../screenshots/storage.png" alt="Depolama ve ağlar">
</td>
<td valign="top">
<h3>🛟 Geri dönen yedekler</h3>
Kesintisiz canlı yedek, saklama kurallı zamanlamalar, yeni makine olarak geri yükleme, doğrulanan sağlama toplamları. restic, Borg, Kopia ile S3, B2, Azure, SFTP ya da diske şifreli ve tekilleştirilmiş uzak kopyalar.
<br><br><img src="../screenshots/backups.png" alt="Geri dönen yedekler">
</td>
</tr>
<tr>
<td valign="top">
<h3>🌐 Birden çok host, tek görünüm</h3>
Hostları tek kullanımlık bir kodla birleştir: ortak veritabanı ya da ek servis yok. Canlı taşıma, yükü dengeleyen bir zamanlayıcı, bakım modu, sırayla güncelleme ve quorum ile fencing'li yüksek erişilebilirlik.
<br><br><img src="../screenshots/ha.png" alt="Birden çok host, tek görünüm">
</td>
<td valign="top">
<h3>🔐 Paylaşılan host için</h3>
Linux hesapları (PAM), LDAP/AD ya da OpenID Connect ile giriş, iki adımlı doğrulama, roller, kotalı projeler, API token'ları ve kurcalanırsa fark edilen etkinlik günlüğü. Varsayılan olarak HTTPS.
<br><br><img src="../screenshots/updates.png" alt="Paylaşılan host için">
</td>
</tr>
</table>

Geri kalan her şey, Proxmox VE ve diğer platformların sunucularını aynı sayfadan yönetmekten alarmlara, raporlara, Kubernetes cluster'larından VMware içe aktarmaya kadar, **[tam özellik listesinde](../features.md)** (İngilizce).

## Nasıl çalışır

```mermaid
flowchart LR
  user["Browser · REST API<br/>Ansible · Terraform"] -- "HTTPS :8420" --> d["virtomird"]
  d -- "libvirt socket" --> lv["libvirt"]
  lv --> vm["QEMU/KVM · LXC"]
  d --> ce["Docker · Podman · containerd"]
  lv --> st["dir · LVM · ZFS · btrfs<br/>NFS · iSCSI · Ceph · LINSTOR"]
  lv --> net["NAT · bridge · VLAN · VXLAN"]
  d -- "PAM · LDAP · OIDC" --> auth["Sign-in"]
  d <-- "HTTPS + join code" --> peer["virtomird (other hosts)"]
  d -- "/api/v1/metrics" --> prom["Prometheus · Grafana"]
```

- **Tek servis, `virtomird`**, root olarak çalışır; çünkü sistemin libvirt soketiyle konuşur ve parolaları PAM ile denetler.
- **Kendi durumunu `/var/lib/virtomir`'de tutar**: sertifika, metrik geçmişi, ayarlar, etkinlik günlüğü. Veritabanı yok.
- **Mevcut makinelerine kendi kendine dokunmaz.** libvirt'te olanı okur ve yalnızca istediğini değiştirir; her değişiklik etkinlik günlüğündedir.
- **Temiz kaldırılır:** `sudo apt purge virtomir` servisi ve ayarlarını siler; makinelerin, disklerin, ağların, yedeklerin ve konteynerlerin yerinde kalır.

<a id="install"></a>
## Kurulum

```sh
# Debian / Ubuntu
sudo install -d -m 0755 /etc/apt/keyrings
sudo curl -fsSL -o /etc/apt/keyrings/virtomir.asc https://onurbaydas.github.io/VirtoMir/virtomir.asc
echo "deb [signed-by=/etc/apt/keyrings/virtomir.asc] https://onurbaydas.github.io/VirtoMir/apt stable main" | sudo tee /etc/apt/sources.list.d/virtomir.list
sudo apt update && sudo apt install virtomir

# Fedora / RHEL 10
sudo curl -fsSL -o /etc/yum.repos.d/virtomir.repo https://onurbaydas.github.io/VirtoMir/virtomir.repo
sudo dnf install virtomir

# Fedora 43+, EPEL 10, openSUSE: Fedora Copr (x86_64, aarch64)
sudo dnf copr enable onurbaydas/virtomir && sudo dnf install virtomir
sudo zypper addrepo https://copr.fedorainfracloud.org/coprs/onurbaydas/virtomir/repo/opensuse-tumbleweed/onurbaydas-virtomir-opensuse-tumbleweed.repo   # Leap 16: opensuse-leap-16.0
sudo zypper install virtomir
```

Sonra `https://127.0.0.1:8420/` adresini aç ve yönetici olarak (`sudo`, `wheel` veya `libvirt` grubu) giriş yap. Tarayıcı kendinden imzalı sertifikayı bir kez onaylamanı ister. İlk giriş yapan yöneticiye hostta eksik olanlar adım adım gösterilir: depolama, yedek yeri, ilk imaj. Yeni kurulum yalnızca hostun kendisinden açılır ve `root` giremez; diğer bilgisayarlardan erişimi ve `root` girişini sen açarsın ([nasıl](../../README.md#install)).

Paketler, tarball, yapılandırma ve kaynaktan derleme: [İngilizce README](../../README.md#install).

Güvenlik sorunlarını lütfen gizli olarak bildir, bkz. [SECURITY.md](../../SECURITY.md).

<a id="contribute"></a>
## Yardım aranıyor

VirtoMir'i tek bir kişi, yapay zekâ kodlama ajanlarıyla birlikte geliştiriyor. Bu kadar hızlı büyümesinin sebebi bu; tipik bir yan projeden daha fazla göze ihtiyaç duymasının sebebi de bu.

- 🧪 **Çalıştır**: Debian, eski bir Ubuntu, Rocky/Alma ya da Arch üzerinde; neyin bozulduğunu anlat.
- 🔍 **Güvenliğe duyarlı kısımları incele**: root olarak çalışır ve girişi yönetir (`internal/auth`, `internal/api`).
- 🔧 **Bizim ulaşamadığımızı test et**: GPU passthrough, Ceph, gerçek BMC'ler, VMware.
- 🌍 **Çevir**: arayüzü ([`web/src/lib/locales`](../../web/src/lib/locales)) ya da bu README'yi ([`docs/i18n`](.)).
- 💻 **Kod yaz**: sunucu gerekmez, `cd web && npm install && npm run dev:demo` tüm arayüzü sahte bir cluster'a karşı çalıştırır. Bir [good first issue](https://github.com/onurbaydas/VirtoMir/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) ile başla, bkz. [CONTRIBUTING.md](../../CONTRIBUTING.md).

Fikirler ve sorular: [Tartışmalar](https://github.com/onurbaydas/VirtoMir/discussions). Hata mı buldun? [Bir issue aç](https://github.com/onurbaydas/VirtoMir/issues/new/choose).

## Teşekkürler

<p><img src="../thanks/mega-bilgisayar.png" alt="Mega Bilgisayar" width="170"><br>Mega Bilgisayar'a teşekkürler.</p>

<p align="center">
  <b>VirtoMir işine yarıyorsa, bir yıldız başkalarının da onu bulmasını sağlar.</b><br><br>
  <a href="https://github.com/onurbaydas/VirtoMir/stargazers"><img src="https://img.shields.io/github/stars/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=e8b931&label=Star" alt="Star"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/fork"><img src="https://img.shields.io/github/forks/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=3b5bdb&label=Fork" alt="Fork"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/subscription"><img src="https://img.shields.io/github/watchers/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=2f9e44&label=Watch" alt="Watch"></a>
</p>

## Lisans

VirtoMir özgür yazılımdır: **GNU Affero Genel Kamu Lisansı v3.0 veya sonrası**, bkz. [LICENSE](../../LICENSE). Kullanabilir, inceleyebilir, değiştirebilir ve paylaşabilirsin; değiştirilmiş bir VirtoMir'i başkalarına ağ üzerinden sunarsan kaynak kodunu da onlara sunmalısın.

Copyright © 2026 Onur Baydas. AGPL yükümlülükleri olmayan ticari lisans için yazara GitHub üzerinden ulaş. Katkılar, iki lisansı da mümkün kılan [Katkıda Bulunan Lisans Sözleşmesi](../../CLA.md) ile kabul edilir.
