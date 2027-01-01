<p align="center"><img src="../brand/logo.svg" alt="VirtoMir logo" width="112" height="112"></p>

<h1 align="center">VirtoMir</h1>

<p align="center"><strong>A Detailed Control Deck for Virtual Environments.</strong><br>
Сучасна веб-панель керування для KVM / QEMU / libvirt, що встановлюється на Linux, який у вас уже працює.</p>

<p align="center">
<a href="../../README.md">English</a> ·
<a href="README.tr.md">Türkçe</a> ·
<a href="README.de.md">Deutsch</a> ·
<a href="README.fr.md">Français</a> ·
<a href="README.es.md">Español</a> ·
<a href="README.pt-BR.md">Português</a> ·
<a href="README.it.md">Italiano</a> ·
<a href="README.pl.md">Polski</a> ·
<a href="README.nl.md">Nederlands</a> ·
<a href="README.ru.md">Русский</a> ·
Українська ·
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
  <a href="https://onurbaydas.github.io/VirtoMir/demo/"><b>▶ Живе демо</b></a> ·
  <a href="#install">Встановлення</a> ·
  <a href="../try-in-a-vm.md">Спробувати у ВМ</a> ·
  <a href="../features.md">Усі можливості</a> ·
  <a href="#contribute">Долучитися</a> ·
  <a href="https://github.com/onurbaydas/VirtoMir/discussions">Обговорення</a>
</p>

<table align="center">
<tr><td align="center"><h3>1</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>0</h3></td><td align="center"><h3>90+</h3></td><td align="center"><h3>16</h3></td><td align="center"><h3>1 s</h3></td></tr>
<tr><td align="center"><sub>бінарник із вбудованим UI</sub></td><td align="center"><sub>баз даних</sub></td><td align="center"><sub>агентів у ВМ</sub></td><td align="center"><sub>можливостей</sub></td><td align="center"><sub>мов README</sub></td><td align="center"><sub>живі графіки</sub></td></tr>
</table>

> Цей переклад підтримує спільнота, і він може відставати від [англійського README](../../README.md).

<p align="center"><img src="../screenshots/tour.gif" alt="VirtoMir" width="100%"></p>

VirtoMir намагається бути двома речами водночас:

- **Без зусиль.** Створіть і запустіть ВМ, майже нічого не знаючи про віртуалізацію.
- **Моторошно детальний.** Кожне налаштування libvirt доступне, змінюване і, так, його можна зламати.

Один виконуваний файл із вбудованим веб-інтерфейсом: без окремого дистрибутива, без бази даних, без агентів усередині машин. Встановіть на хост із KVM, відкрийте `https://127.0.0.1:8420/` і увійдіть своїм обліковим записом Linux.

> **Стан: 1.6.0.** Перевірено на Ubuntu 26.04 і Fedora 44, на окремих хостах і невеликих кластерах. Також працює в продакшені на фізичному сервері з Ubuntu 22.04 (libvirt 8.0, QEMU 6.2, агреговані мережеві карти) з чотирма робочими машинами. Високу доступність ще не перевіряли на справжньому обладнанні з BMC, імпорт із VMware експериментальний. Від версії 1.4 він керує й серверами інших платформ: Proxmox VE, XCP-ng і звичайні хости KVM перевірено на справжніх серверах; VMware, Hyper-V, oVirt, Nutanix і OpenStack — експериментальні. Від версії 1.5 він керує й тим, що працює всередині серверів (бета): службами, оновленнями, дисками, контейнерами тощо, [перевірено на шести дистрибутивах Linux і у Windows](../servers.md). Нове в 1.6, експериментально: машини в публічних хмарах, приватні мережі між серверами та публікація сайтів, машини, що працюють просто з резервної копії, і повернення до будь-якого моменту. Нове в 1.7, експериментально: мовні моделі та черга завдань на GPU хоста, пули робочих столів, хмара як другий майданчик і машини, що продовжують роботу на іншому хості разом із вмістом пам'яті. Перевірте його, перш ніж довіряти продакшн, і розкажіть у [#1](https://github.com/onurbaydas/VirtoMir/issues/1), що не працює.

> [!TIP]
> **Подобається напрям? Поставте ⭐.** VirtoMir робить одна людина: за зірками його знаходять інші, і вони підтримують проєкт. Щоб дізнаватися про нові версії: **Watch → Custom → Releases**.

> [!NOTE]
> **Спробували? Розкажіть за 30 секунд. (без реєстрації)** [Відкрийте форму швидкого відгуку](https://tally.so/r/db904z), виберіть 😀 😐 😞 або 💡 і, якщо хочете, додайте речення. У VirtoMir кнопка 💬 внизу бічної панелі відкриває ту саму форму з уже заповненими версіями. Якщо маєте акаунт GitHub, підійде й [форма issue](https://github.com/onurbaydas/VirtoMir/issues/new?template=quick_feedback.yml).

## Спробуйте за 30 секунд

| | |
|---|---|
| **Просто подивитися** | Поклацайте [онлайн-демо](https://onurbaydas.github.io/VirtoMir/demo/): вигадані хости, нічого не треба встановлювати. |
| **Одноразовий хост** | Одна команда створює тестову ВМ із VirtoMir усередині: [Спробуйте VirtoMir, не чіпаючи своїх серверів](../try-in-a-vm.md). |
| **Debian / Ubuntu** | `sudo apt install ./virtomir_1.6.0_amd64.deb` — [останній реліз](https://github.com/onurbaydas/VirtoMir/releases/latest) |
| **Fedora / RHEL** | `sudo dnf install ./virtomir-1.6.0-1.x86_64.rpm` — [останній реліз](https://github.com/onurbaydas/VirtoMir/releases/latest) |
| **Fedora / RHEL / openSUSE (Copr)** | `sudo dnf copr enable onurbaydas/virtomir && sudo dnf install virtomir` — [Fedora Copr](https://copr.fedorainfracloud.org/coprs/onurbaydas/virtomir/) |

Пакет сам довстановить libvirt і QEMU/KVM, якщо їх немає, і запустить службу на `127.0.0.1:8420`. Брандмауера й мереж він не чіпає.

## Чому VirtoMir?

| | **VirtoMir** | Cockpit Machines | virt-manager | Proxmox VE |
|---|:---:|:---:|:---:|:---:|
| Встановлюється на наявний Linux | ✅ | ✅ | ✅ | ❌ це сама ОС |
| У браузері | ✅ | ✅ | ❌ настільний застосунок | ✅ |
| Кожне налаштування libvirt, з XML-діфом перед збереженням | ✅ | ➖ базові налаштування | ✅ | ➖ не libvirt |
| Історія кожної зміни, відкат одним кліком | ✅ | ❌ | ❌ | ❌ |
| Живі графіки й 30 днів історії з коробки | ✅ | ➖ | ❌ | ✅ |
| Знімки, резервні копії за розкладом, зовнішні копії | ✅ | ➖ знімки | ➖ знімки | ✅ |
| Кілька хостів, жива міграція, висока доступність | ✅ | ➖ міграція | ➖ міграція | ✅ |

VirtoMir посередині: простий, як Cockpit, і ретельний, як «сирий» XML libvirt.

## Головне

<table>
<tr>
<td width="50%" valign="top">
<h3>🖥️ Машини в усіх подробицях</h3>
Майстер питає лише те, що потрібно будь-якій машині (ISO, хмарний образ із cloud-init або наявний диск), а за ним — усі налаштування libvirt: топологія та прив'язка CPU, huge pages, NUMA, прокидання PCI/USB, vGPU, TPM, Secure Boot, консоль у браузері через VNC або SPICE.
<br><br><img src="../screenshots/machine-performance.png" alt="Машини в усіх подробицях">
</td>
<td width="50%" valign="top">
<h3>🕰️ Що змінилося і коли</h3>
Зберігається кожна версія визначення машини, зокрема зміни через <code>virsh</code>. Хронологія збирає події життєвого циклу, зміни, знімки, резервні копії та сповіщення в один список: відповідь на «вчора ж працювало».
<br><br><img src="../screenshots/timeline.png" alt="Що змінилося і коли">
</td>
</tr>
<tr>
<td valign="top">
<h3>💾 Сховища та мережі</h3>
Пули в каталогах, LVM, ZFS, btrfs, NFS, iSCSI і Ceph; NFS-, SMB- та iSCSI-цілі в локальній мережі знаходяться й підключаються одним кліком. Мережі NAT, мости (зокрема через Wi-Fi), VLAN і VXLAN, а зміни мережі самого хоста відкочуються самі, якщо ви втратили зв'язок.
<br><br><img src="../screenshots/storage.png" alt="Сховища та мережі">
</td>
<td valign="top">
<h3>🛟 Резервні копії, що повертаються</h3>
Живі копії без простою, розклади зі зберіганням, відновлення як нова машина, перевірка контрольних сум. Зовнішні копії через restic, Borg, Kopia у S3, B2, Azure, SFTP або на диск — зашифровані й із дедуплікацією.
<br><br><img src="../screenshots/backups.png" alt="Резервні копії, що повертаються">
</td>
</tr>
<tr>
<td valign="top">
<h3>🌐 Багато хостів — один вигляд</h3>
Об'єднуйте хости одноразовим кодом: без спільної бази даних і додаткових служб. Жива міграція, планувальник, що вирівнює навантаження, режим обслуговування, поетапне оновлення та висока доступність із кворумом і фенсингом.
<br><br><img src="../screenshots/ha.png" alt="Багато хостів — один вигляд">
</td>
<td valign="top">
<h3>🔐 Для спільного хоста</h3>
Вхід через облікові записи Linux (PAM), LDAP/AD або OpenID Connect, двоетапний вхід, ролі, проєкти з квотами, API-токени та журнал дій, захищений від підробки. HTTPS за замовчуванням.
<br><br><img src="../screenshots/updates.png" alt="Для спільного хоста">
</td>
</tr>
</table>

Усе інше — від керування серверами Proxmox VE та інших платформ на тій самій сторінці, сповіщень і звітів до кластерів Kubernetes та імпорту з VMware — у **[повному переліку можливостей](../features.md)** (англійською).

## Як це працює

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

- **Одна служба, `virtomird`**, працює від root, бо звертається до системного сокета libvirt і перевіряє паролі через PAM.
- **Власний стан у `/var/lib/virtomir`**: сертифікат, історія метрик, налаштування, журнал дій. Без бази даних.
- **Ніколи сама не чіпає наявні машини.** Читає те, що є в libvirt, і змінює лише те, про що ви просите; кожна зміна потрапляє до журналу дій.
- **Видаляється чисто:** `sudo apt purge virtomir` видаляє службу та її налаштування; машини, диски, мережі, резервні копії й контейнери залишаються.

<a id="install"></a>
## Встановлення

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

Потім відкрийте `https://127.0.0.1:8420/` і увійдіть як адміністратор (групи `sudo`, `wheel` або `libvirt`). Браузер один раз попросить прийняти самопідписаний сертифікат. Першого адміністратора проведуть тим, чого хосту ще бракує: сховище, місце для резервних копій, перший образ. Нове встановлення доступне лише із самого хоста, а `root` увійти не може; відкрити те й інше вирішуєте ви ([як це зробити](../../README.md#install)).

Пакети, tar-архів, налаштування та збирання з вихідних кодів: [англійський README](../../README.md#install).

Про проблеми безпеки повідомляйте приватно, див. [SECURITY.md](../../SECURITY.md).

<a id="contribute"></a>
## Потрібна допомога

VirtoMir створює одна людина разом з ІІ-агентами для програмування. Тому він виріс так швидко, і тому йому потрібно більше очей, ніж звичайному хобі-проєкту.

- 🧪 **Запустіть** на Debian, старішій Ubuntu, Rocky/Alma або Arch і розкажіть, що ламається.
- 🔍 **Перевірте чутливі до безпеки частини**: він працює від root і відповідає за вхід (`internal/auth`, `internal/api`).
- 🔧 **Перевірте те, до чого ми не дотягуємося**: прокидання GPU, Ceph, справжні BMC, VMware.
- 🌍 **Перекладайте**: інтерфейс ([`web/src/lib/locales`](../../web/src/lib/locales)) або цей README ([`docs/i18n`](.)).
- 💻 **Пишіть код**: сервер не потрібен, `cd web && npm install && npm run dev:demo` запускає весь інтерфейс на імітованому кластері. Почніть із [good first issue](https://github.com/onurbaydas/VirtoMir/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22), див. [CONTRIBUTING.md](../../CONTRIBUTING.md).

Ідеї та питання: [Обговорення](https://github.com/onurbaydas/VirtoMir/discussions). Знайшли помилку? [Відкрийте issue](https://github.com/onurbaydas/VirtoMir/issues/new/choose).

## Подяки

<p><img src="../thanks/mega-bilgisayar.png" alt="Mega Bilgisayar" width="170"><br>Дякуємо Mega Bilgisayar.</p>

<p align="center">
  <b>Якщо VirtoMir вам корисний, зірка допоможе іншим його знайти.</b><br><br>
  <a href="https://github.com/onurbaydas/VirtoMir/stargazers"><img src="https://img.shields.io/github/stars/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=e8b931&label=Star" alt="Star"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/fork"><img src="https://img.shields.io/github/forks/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=3b5bdb&label=Fork" alt="Fork"></a>
  <a href="https://github.com/onurbaydas/VirtoMir/subscription"><img src="https://img.shields.io/github/watchers/onurbaydas/VirtoMir?style=for-the-badge&logo=github&color=2f9e44&label=Watch" alt="Watch"></a>
</p>

## Ліцензія

VirtoMir — вільне ПЗ: **GNU Affero General Public License v3.0 або новіша**, див. [LICENSE](../../LICENSE). Його можна використовувати, вивчати, змінювати й поширювати; якщо ви надаєте змінений VirtoMir іншим через мережу, ви маєте надати їм і вихідний код.

Copyright © 2026 Onur Baydas. Щодо комерційної ліцензії без зобов'язань AGPL зв'яжіться з автором через GitHub. Внески приймаються на умовах [Contributor License Agreement](../../CLA.md), що зберігає можливість обох ліцензій.
