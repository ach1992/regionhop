> **راهنمای Fork نگه‌داری‌شده:** [راهنمای اصلی](README.md) مرجع جزئیات فعلی تنظیمات، CLI، امنیت و انتشار است.

<div align="center">

**[English](README.md) · [Русский](README.ru.md) · فارسی · [中文](README.zh.md)**

# regionhop

</div>

<div dir="rtl">

<div align="center">

**مدیریت چندین تونل چندمنطقه‌ای Psiphon روی یک سرور لینوکسی.**
پنل وب + خط فرمان SSH. پراکسی بومی SOCKS5 و HTTP، با دسترسی پیش‌فرض فقط محلی.

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go](https://img.shields.io/badge/panel-Go-00ADD8)](panel)
[![Platform](https://img.shields.io/badge/platform-Debian%2FUbuntu%2FFedora%2FArch%20(systemd)-informational)](install.sh)
[![Release](https://img.shields.io/github/v/release/ach1992/regionhop)](https://github.com/ach1992/regionhop/releases/latest)

</div>

---

در افزودن یا ویرایش هر لوکیشن، موتور خروجی را بین Psiphon و WARP انتخاب کنید. گزینه پیش‌فرض Psiphon است. برای اتصال اولیه WARP از Psiphon، WireGuard، SOCKS5، HTTP یا Xray استفاده کنید. در تنظیمات، «گروه‌های اتصال» را برای محدودیت اتصال هم‌زمان و فاصله بین نوبت‌های یک حساب بسازید. گزینه Any به کشور خاصی وابسته نیست. استفاده اضطراری از سایفون به‌صورت پیش‌فرض خاموش است. [راهنمای نصب و بازیابی](docs/WARP.md)

WARP خطاهای اتصال را با اتصال تازه بررسی می‌کند و برای هر خروجی تأییدشده کش DNS جداگانه دارد. [جزئیات](docs/WARP.md#reachability-and-dns)

## فهرست

- [کاری که regionhop انجام می‌دهد](#کاری-که-regionhop-انجام-می‌دهد)
- [پیش‌نیازها](#پیش‌نیازها)
- [نصب](#نصب)
- [پیش از افزودن یک لوکیشن](#پیش-از-افزودن-یک-لوکیشن)
- [نحوهٔ استفاده](#نحوهٔ-استفاده)
- [مناطق موجود](#مناطق-موجود)
- [منطقهٔ خروجی](#منطقهٔ-خروجی)
- [Upstream](#upstream)
- [ربات تلگرام](#ربات-تلگرام)
- [مدیریت از طریق SSH](#مدیریت-از-طریق-ssh)
- [به‌روزرسانی](#به‌روزرسانی)
- [ساختار ریپازیتوری](#ساختار-ریپازیتوری)
- [مدل امنیتی](#مدل-امنیتی)
- [حذف کامل](#حذف-کامل)
- [مجوز](#مجوز)

## کاری که regionhop انجام می‌دهد

regionhop چند نمونه از
[`psiphon-tunnel-core`](https://github.com/psiphon-labs/psiphon-tunnel-core)
را روی یک سرور اجرا می‌کند؛ هرکدام برای خروج از یک منطقهٔ متفاوت Psiphon
تنظیم شده‌اند. هر نمونه می‌تواند SOCKS5 (‏TCP و UDP در صورت پشتیبانی)، HTTP یا هر دو را ارائه دهد.
دسترسی به‌صورت پیش‌فرض محلی است؛ Allowlist یا Public Access باید صریح انتخاب شود. یک پنل وب کوچک به
زبان Go امکان افزودن، حذف، روشن/خاموش‌کردن و مشاهدهٔ لاگ هر منطقه، و همچنین
دیدن این‌که واقعاً کدام‌یک متصل است را فراهم می‌کند؛ همین کارها از طریق SSH و
با دستور `psictl` هم در دسترس‌اند.

- 🌍 **چند منطقه روی یک سرور** — هر تعداد تونل که بخواهید، هرکدام در یک سرویس مجزای systemd
- 🔒 **سیاست دسترسی** — رابط شبکه، فهرست IP/CIDR مجاز و احراز هویت اختیاری برای هر لوکیشن؛ کنترل بومی و قوانین فایروال مختص پورت‌های مدیریت‌شده
- 🖥 **پنل وب** — رمز عبور به‌صورت هش bcrypt، کوکی‌های نشست امضاشده، قفل‌شدن پس از تلاش‌های ناموفق ورود، پورت تصادفی هنگام نصب
- 📡 **وضعیت واقعی اتصال** — داشبورد بر اساس اعلان‌های خود تونل وضعیت *connecting* یا *active* را نشان می‌دهد، به‌همراه منطقهٔ خروجی و پرچم آن پس از اتصال
- 🔀 **آپ‌استریم** — روی سرورهایی که شبکه‌شان Psiphon را مسدود می‌کند، همهٔ تونل‌ها ابتدا از یک پراکسی SOCKS/HTTP یا یک لینک V2Ray (‏VLESS/VMess/Trojan/Shadowsocks؛ با Xray داخلی اجرا می‌شود) عبور می‌کنند — بخش [Upstream](#upstream) را ببینید
- 🤖 **ربات تلگرام** — مدیریت پنل با دکمه‌های شیشه‌ای از تلگرام: افزودن لوکیشن، ری‌استارت، تست، حذف و دریافت بکاپ
- ⌨️ **کنترل از طریق SSH** — دستور `psictl list|locations|show|add|edit|start|stop|restart|remove|test|logs` برای کسانی که ترمینال را ترجیح می‌دهند
- ⚙️ **کاملاً مبتنی بر systemd** — هر تونل و خودِ پنل یک سرویس معمولی systemd هستند: `systemctl status`، `journalctl`، راه‌اندازی مجدد خودکار هنگام خطا
- 🔄 **به‌روزرسانی خودکار** — با یک دستور آخرین نسخه دریافت و پنل ری‌استارت می‌شود؛ داشبورد خودش اعلام می‌کند که نسخهٔ جدیدی موجود است

## پیش‌نیازها

- یک سرور با systemd و یکی از مدیرهای بسته `apt-get`، `dnf` یا `pacman`، قابل دسترسی از طریق SSH به‌عنوان root (یا کاربری که به `sudo` دسترسی دارد). انتظار می‌رود روی این‌ها کار کند: Debian 11/12 و جدیدتر، Ubuntu 20.04/22.04/24.04 و جدیدتر، Fedora، Arch Linux (و مشتقاتی مثل Manjaro). توزیع‌های **بدون systemd** (مثل Alpine) پشتیبانی **نمی‌شوند**
- معماری `amd64`، `arm64` یا `armv7` برای مسیر سریع (یک بستهٔ آماده، بدون نیاز به Go)؛ در معماری‌های دیگر Go نصب می‌شود و همه‌چیز به‌صورت خودکار از سورس ساخته می‌شود — بقیهٔ مراحل نصب یکسان است
- تنظیمات (config) دیپلوی Psiphon مخصوص خودتان (به بخش [پیش از افزودن یک لوکیشن](#پیش-از-افزودن-یک-لوکیشن) مراجعه کنید)

## نصب

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh)
```

این دستور یک منوی تعاملی باز می‌کند. برای اولین اجرا گزینهٔ **۱) Full setup**
را انتخاب کنید — معماری سرور شما را تشخیص می‌دهد و یک بستهٔ واحد را از
[آخرین انتشار](https://github.com/ach1992/regionhop/releases/latest) دانلود
می‌کند که هم پنل و هم `ConsoleClient` مربوط به `psiphon-tunnel-core` در آن
آماده است (روی `amd64`/`arm64`/`armv7` نیازی به Go نیست؛ در معماری‌های دیگر Go
نصب می‌شود و همه‌چیز از سورس ساخته می‌شود)، سرویس‌های systemd را نصب می‌کند،
قوانین فایروال مختص سیاست دسترسی هر لوکیشن را نصب
می‌کند، و از شما می‌خواهد رمز عبور مدیریتی پنل را تنظیم کنید. در انتها آدرس
پنل چاپ می‌شود — شامل یک پیشوند مسیر تصادفی (مثلاً
`http://1.2.3.4:34521/a1b2c3d4e5f6/`)، نه فقط یک پورت تصادفی. کل آدرس را
نگه دارید؛ بدون مسیر پنل باز نمی‌شود.

**آدرس را گم کرده‌اید؟** روی سرور دستور `sudo psictl panel-url` را اجرا کنید،
یا منوی نصب‌کننده را باز کنید و **Show panel address** (گزینهٔ ۱۱) را
انتخاب کنید. آدرس از `PANEL_LISTEN` و `PANEL_PATH_PREFIX` در
`/opt/psi-panel/panel/panel.env` ساخته می‌شود. (`psictl panel-url` یک دستور
شل است، نه چیزی برای تایپ در منو — منو فقط عدد می‌پذیرد.)

می‌توانید همین دستور را هر زمان دوباره اجرا کنید تا منو دوباره باز شود (بازساخت
هستهٔ تونل، تغییر رمز عبور، بررسی وضعیت، حذف کامل و غیره) — این اسکریپت
ایدمپوتنت (بی‌اثر در اجرای تکراری) است.

> هم پنل و هم `ConsoleClient` (هستهٔ تونل Psiphon) در هر انتشار با هم در یک
> بستهٔ `regionhop-linux-<arch>.tar.gz` عرضه می‌شوند — برای `amd64`،
> `arm64` و `armv7`. هر انتشار regionhop نسخهٔ `ConsoleClient` را ثابت
> می‌کند و `psictl update` همان بستهٔ ثابت را نصب می‌کند، نه آخرین سورس
> Psiphon را.

## پیش از افزودن یک لوکیشن

Psiphon به یک تنظیمات (`PropagationChannelId`، `SponsorId` و معمولاً
`RemoteServerListUrl`/کلیدهای عمومی امضا) نیاز دارد که باید توسط
[Psiphon Inc.](https://psiphon.ca) به شما به‌عنوان یک شریک ثبت‌شده اعطا شده
باشد — regionhop هیچ راهی برای تولید یا دریافت این‌ها ندارد و هیچ‌کدام را
همراه خودش عرضه نمی‌کند. تنظیمات خودتان را به‌صورت یک شیء JSON در صفحهٔ
**Psiphon config** پنل (یا از طریق گزینهٔ منوی نصب‌کننده با عنوان
**Set Psiphon PropagationChannelId/SponsorId**) وارد کنید، پیش از افزودن
اولین لوکیشن؛ هر لوکیشنی که پس از آن اضافه شود، این تنظیمات را به‌طور خودکار
دریافت می‌کند.

مقادیر `EgressRegion`، `LocalSocksProxyPort`، `ListenInterface` و
`DataRootDirectory` همیشه توسط خود regionhop تعیین می‌شوند و با هیچ‌چیزی که
شما وارد کنید قابل بازنویسی نیستند. انتخاب پروتکل، پورت، رابط شبکه،
دسترسی و احراز هویت هر لوکیشن از تنظیمات خود آن اعمال می‌شود.

## نحوهٔ استفاده

آدرس پنل که در پایان نصب چاپ شده را باز کنید، وارد شوید، و سپس:

۱. **Settings → Psiphon config** — تنظیمات دیپلوی خودتان را یک‌بار وارد کنید
۲. فرم **Add location** را که پیش‌فرض بسته است باز کنید — نام، منطقه، SOCKS5 و/یا HTTP، پورت خودکار یا دستی، سیاست دسترسی و احراز هویت اختیاری را انتخاب کنید
۳. تغییر وضعیت از **connecting** به **active** را ببینید و ستون پرچم را که با منطقه‌ای که Psiphon واقعاً به آن متصل شده پر می‌شود مشاهده کنید
۴. در صورت نیاز روی هر لوکیشن **Edit** / **Restart** / **Stop** / **Remove** / **Logs** بزنید. تغییر نام نمایشی شناسه و دادهٔ سرویس را تغییر نمی‌دهد.

در **Settings** بخش موردنیاز را باز کنید. در موبایل نام، منطقه، آدرس و عملیات هر لوکیشن قابل مشاهده است.

**تست سرعت و بهینه‌سازی هوشمند:** برای Download یا Upload، حالت پیش‌فرض Quick است. حالت Capacity با ۱، ۴ یا ۸ اتصال، پس از ۱٫۵ ثانیه آماده‌سازی، میانگین و اوج یک‌ثانیه‌ای را در بازهٔ ۳ یا ۵ ثانیه‌ای می‌سنجد. تأیید انتقال‌ها ممکن است بیشتر طول بکشد. اندازهٔ درخواست‌ها با زمان انتقال تنظیم می‌شود. تغییر انتخاب آزمون، تست سرعت جاری پنل و ادامهٔ صف Test All را لغو می‌کند. سقف پیش‌فرض هر خروجی ۱۲۸ MiB است و آزمایش می‌تواند اتصال‌های فعال را کند کند. آزمایش دستی مسیر فعال را می‌سنجد. اهداف سرعت فقط برای Psiphon مستقیم کاربرد دارند و روی WARP یا اتصال اولیهٔ آن اثری ندارند. شکست انتقال، سرعت صفر محسوب نمی‌شود. در Add/Edit location می‌توانید Smart Optimization را فعال کنید، هدف دانلود و آپلود و فاصله بررسی را جداگانه تعیین کنید و ذخیره کنید. این قابلیت برای Pool تک‌تونلی و چندتونلی کار می‌کند. در هر نوبت یک عضو به‌ترتیب بررسی می‌شود؛ برای N عضو، یک دور کامل معمولاً N برابر فاصله بررسی زمان می‌برد. فقط عضو ضعیف با گزینه بهتر در همان منطقه جایگزین می‌شود؛ اتصال‌های موجود روی تونل قبلی می‌مانند. این قابلیت پیش‌فرض خاموش است؛ اهداف سقف سرعت نیستند و تعویض سرور در همان منطقه ممکن است IP خروجی را تغییر دهد. سرعت و پشتیبانی Provider تضمین نمی‌شود. جزئیات و محدودیت‌های واقعی در [راهنمای بهینه‌سازی](README.md#throughput-diagnostics-and-smart-optimization) و [راهنمای UDP/DNS/QUIC](README.md#socks5-udp-dns-and-quic) آمده است.

مذاکرهٔ اتصال‌های پذیرفته‌شده در SOCKS بومی به‌صورت هم‌زمان انجام می‌شود؛ مذاکرهٔ کند یک کاربر، برقراری اتصال کاربر بعدی را معطل نمی‌کند. این اصلاح به برقراری اتصال در مسیرهای پرتأخیر کمک می‌کند، نه تضمین سرعت انتقال پایدار. احراز هویت، سیاست دسترسی و مهلت مذاکره بدون تغییرند و نیازی به تغییر تنظیمات نیست.

در فرم Add/Edit، بخش **تنظیمات پیشرفته → SSH channel window** امکان تعیین اندازهٔ Window اختصاصی هر لوکیشن را دارد. خالی یا ۰ یعنی ارث‌بری از تنظیمات سراسری (پیش‌فرض Core در صورت نبود تنظیم ۴ است)؛ مقادیر ۱ تا ۱۲۸ بر حسب بسته‌های 32 KiB هستند. مقدار بزرگ‌تر ممکن است دانلود را سریع‌تر کند، اما تأخیر یا آپلود را بدتر کند. برای جزئیات و CLI به [راهنمای تنظیم و تست سرعت](README.md#throughput-diagnostics-and-smart-optimization) مراجعه کنید.

**Adaptive Window و Quality-aware Pool:** دو گزینهٔ مستقل و اختیاری Core هستند که به‌ترتیب اعتبار دریافت کانال SSH و انتخاب تونل برای اتصال‌های جدید را با مشاهدهٔ کیفیت مسیر تنظیم می‌کنند. تنظیمات دستی و Smart Optimization حفظ می‌شوند و قابلیت‌های جدید پیش‌فرض خاموش‌اند. در فرم Add/Edit، بخش تنظیمات پیشرفته، هر دو گزینه و تعداد تونل‌های درخواستی (۱ تا ۳۲؛ خالی یا ۰ برای ارث‌بری) در دسترس‌اند. از طریق JSON فرمان `psictl` نیز قابل مدیریت‌اند. نتیجه به مسیر و بار کاری بستگی دارد؛ قبل از فعال‌سازی، سرعت و تأخیر را با حالت پایه مقایسه کنید. [راهنمای تنظیمات](README.md#managing-it-over-ssh).

## مناطق موجود

این‌ها مناطق پیشنهادی هستند؛ **Any (no preference)** انتخاب را به Psiphon می‌سپارد و کد دوحرفی سفارشی نیز پذیرفته می‌شود. در دسترس بودن منطقه به ارائه‌دهنده بستگی دارد.

**اروپا 🌍**

| | منطقه | کد |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1f9.svg" width="20" alt="AT"> | Austria | `AT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ea.svg" width="20" alt="BE"> | Belgium | `BE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ec.svg" width="20" alt="BG"> | Bulgaria | `BG` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ff.svg" width="20" alt="CZ"> | Czechia | `CZ` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1f0.svg" width="20" alt="DK"> | Denmark | `DK` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1ea.svg" width="20" alt="EE"> | Estonia | `EE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1ee.svg" width="20" alt="FI"> | Finland | `FI` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1f7.svg" width="20" alt="FR"> | France | `FR` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1ea.svg" width="20" alt="DE"> | Germany | `DE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1ea.svg" width="20" alt="IE"> | Ireland | `IE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f9.svg" width="20" alt="IT"> | Italy | `IT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f1-1f1f9.svg" width="20" alt="LT"> | Lithuania | `LT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f1.svg" width="20" alt="NL"> | Netherlands | `NL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f4.svg" width="20" alt="NO"> | Norway | `NO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f5-1f1f1.svg" width="20" alt="PL"> | Poland | `PL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f4.svg" width="20" alt="RO"> | Romania | `RO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f8.svg" width="20" alt="RS"> | Serbia | `RS` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1f8.svg" width="20" alt="ES"> | Spain | `ES` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ea.svg" width="20" alt="SE"> | Sweden | `SE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ed.svg" width="20" alt="CH"> | Switzerland | `CH` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ec-1f1e7.svg" width="20" alt="GB"> | United Kingdom | `GB` |

**آسیا 🌏**

| | منطقه | کد |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f3.svg" width="20" alt="IN"> | India | `IN` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1e9.svg" width="20" alt="ID"> | Indonesia | `ID` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ef-1f1f5.svg" width="20" alt="JP"> | Japan | `JP` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ec.svg" width="20" alt="SG"> | Singapore | `SG` |

**آمریکای شمالی 🌎**

| | منطقه | کد |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1e6.svg" width="20" alt="CA"> | Canada | `CA` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1fa-1f1f8.svg" width="20" alt="US"> | United States | `US` |

**آمریکای جنوبی 🌎**

| | منطقه | کد |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1f7.svg" width="20" alt="BR"> | Brazil | `BR` |

**اقیانوسیه 🌏**

| | منطقه | کد |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1fa.svg" width="20" alt="AU"> | Australia | `AU` |

Psiphon فقط کشور خروجی را انتخاب می‌کند، نه یک شهر مشخص.

## منطقهٔ خروجی

به‌محض این‌که یک لوکیشن وضعیت **active** را نشان دهد، ستون پرچم در داشبورد،
منطقهٔ سروری از Psiphon که تونل واقعاً به آن متصل شده را همراه با پرچمش نشان
می‌دهد. این اطلاعات از اعلان اختصاصی `ConnectedServerRegion` خودِ
`psiphon-tunnel-core` در لاگ سیستم خوانده می‌شود — بدون هیچ درخواست خروجی و
بدون هیچ سرویس شخص‌ثالثی.

## Upstream

اگر شبکهٔ سرور Psiphon را مسدود یا کند می‌کند، در **Settings → Upstream** یک upstream تنظیم کنید. از آن به بعد هر لوکیشن از طریق آن به Psiphon وصل می‌شود و لوکیشن‌های در حال اجرا برای اعمال تغییر ری‌استارت می‌شوند:

- **پراکسی SOCKS / HTTP** — آدرسی مانند `socks5://127.0.0.1:1080` یا `http://user:pass@host:3128` (به پارامتر `UpstreamProxyUrl` خودِ Psiphon داده می‌شود).
- **V2Ray** — یک لینک `vless://`، `vmess://`، `trojan://` یا `ss://`، یا JSON خروجی Xray را وارد کنید. regionhop آن را با Xray داخلی (`regionhop-upstream.service`) پشت یک ورودی SOCKS فقط روی `127.0.0.1:18999` اجرا می‌کند و پیش از اعمال، کانفیگ را با `xray run -test` بررسی می‌کند.

## ربات تلگرام

پنل را با دکمه‌های شیشه‌ای از تلگرام مدیریت کنید.

1. در تلگرام با **@BotFather** یک ربات بسازید و **توکن** آن را بردارید.
2. **آیدی عددی** خودتان را پیدا کنید: ربات تازه را باز کنید و `/start` بفرستید تا عددتان را بگوید (نام کاربری مثل `@name` کار نمی‌کند).
3. در پنل **Settings ← Telegram bot** را باز کنید، تیک روشن‌کردن ربات را بزنید، توکن و آیدی عددی را وارد کنید (برای چند ادمین با کاما جدا کنید) و ذخیره کنید. پنل نام ربات را از تلگرام می‌خواند و نشان می‌دهد و به هر ادمین یک پیام سلام می‌فرستد. اگر ادمینی هنوز ربات را باز نکرده، اول در آن **Start** را بزند.

کارهایی که در ربات می‌شود:

- **منو** (`/menu`): 📋 لوکیشن‌ها، ➕ افزودن لوکیشن، 🔄 ری‌استارت همه، 💾 بکاپ و راهنما.
- **لوکیشن‌ها**: هر لوکیشن با وضعیت و کشور خروجی. روی هر کدام بزنید تا کارتش باز شود: 🔄 *آی‌پی جدید*، 🧪 *تست* (پینگ و آی‌پی خروجی)، 🔎 *Google* (باز بودن Google/Gemini از آن آی‌پی)، ⏹ *توقف* / ▶ *شروع*، 🗑 *حذف*. کارت همان‌جا به‌روز می‌شود.
- **افزودن لوکیشن**: کشور را از دکمه‌ها انتخاب کنید و تأیید کنید. اسم لوکیشن از کد کشور ساخته می‌شود (`gb`، `gb-2`، …).
- **بکاپ**: `/backup` همان فایل JSON بخش *Settings ← Backup* را می‌فرستد.
### دستورها

| دستور | کاربرد |
|---|---|
| `/menu` | منوی اصلی |
| `/list` | لوکیشن‌ها و وضعیتشان |
| `/add` | انتخاب کشور با دکمه و افزودن لوکیشن |
| `/add <name> <REGION>` | افزودن با اسم دلخواه، مثلاً `/add uk GB` |
| `/restart <name>` | ری‌استارت یک لوکیشن (آی‌پی جدید) |
| `/on <name>  ·  /stop <name>` | روشن یا خاموش کردن یک لوکیشن |
| `/test <name>` | پینگ و آی‌پی خروجی |
| `/google <name>` | باز بودن Google/Gemini از آی‌پی آن |
| `/remove <name>` | حذف لوکیشن (تأیید می‌خواهد) |
| `/regions` | فهرست کد کشورها |
| `/backup` | ارسال فایل بکاپ |
| `/help` | راهنما |

فقط آیدی‌هایی که در پنل وارد کرده‌اید، و فقط در چت خصوصی با ربات، دستور می‌دهند؛ به بقیه فقط آیدی خودشان نشان داده می‌شود. پیام‌های قدیمی بعد از ری‌استارت نادیده گرفته می‌شوند و حذف لوکیشن و ری‌استارت همه تأیید می‌خواهند. پنل فقط باید به `api.telegram.org` دسترسی داشته باشد (polling است؛ وب‌هوک و پورت باز لازم نیست). توکن در `/opt/psi-panel/data/telegram.json` (دسترسی 0600) ذخیره می‌شود و دوباره نمایش داده نمی‌شود. توجه: بکاپی که از تلگرام می‌گذرد شامل کانفیگ Psiphon شماست؛ فقط به کسانی ادمین بدهید که به آن‌ها اعتماد دارید.

## مدیریت از طریق SSH

برای ایجاد، ویرایش، مشاهده و حذف لوکیشن با CLI و نمونهٔ JSON معتبر، [راهنمای فعلی CLI](README.md#managing-it-over-ssh) را ببینید.

```bash
psictl list                 # نمایش همهٔ سرویس‌های لوکیشن‌ها
psictl start de-1           # فعال و روشن‌کردن یک لوکیشن
psictl stop de-1
psictl restart de-1
psictl test de-1 download   # تست سرعت دانلود؛ upload و حالت‌های aggregate نیز موجودند
psictl logs de-1            # ۲۰۰ خط آخر لاگ
psictl panel-url             # نمایش دوبارهٔ آدرس پنل (با root اجرا کنید)
psictl panel-restart
psictl panel-logs
psictl check-update          # مقایسهٔ نسخهٔ نصب‌شده با آخرین انتشار در GitHub
psictl update                # به‌روزرسانی نصب به آخرین انتشار معتبر
```

## به‌روزرسانی

پنل انتشار جدید را هر ساعت بررسی می‌کند و در داشبورد دکمهٔ **Update now** را نمایش می‌دهد. برای بررسی در لحظه از `psictl check-update` استفاده کنید. دکمهٔ Update now یک Helper ثابت متعلق به root را با مجوز محدود NOPASSWD در `sudoers` اجرا می‌کند، نه یک Shell آزاد.

به‌روزرسانی از SSH:

```bash
psictl update
```

یا بدون نصب `psictl`:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh) update
```

به‌روزرسانی، Full setup و **Reinstall/rebuild core + panel** فقط سورس و بستهٔ Release منتشرشده و معتبر Fork را مصرف می‌کنند. Checkout محلی تغییر‌یافته بدون بازنویسی فایل‌ها رد می‌شود. پنل، ConsoleClient، Xray و اطلاعات نسخه با هم جایگزین می‌شوند؛ پردازش‌های در حال اجرای لوکیشن تا Restart بعدی از Core قبلی استفاده می‌کنند. داده‌های لوکیشن با به‌روزرسانی باینری جایگزین نمی‌شوند. برای جزئیات اعتبارسنجی، بازیابی در صورت خطا و بررسی وضعیت به‌روزرسانی، [راهنمای اصلی](README.md#updating) را ببینید.

## ساختار ریپازیتوری

| مسیر | کاربرد |
|---|---|
| `install.sh` | نصب‌کنندهٔ تعاملی/منو، اجرای دوباره‌اش بی‌خطر است |
| `panel/` | پنل وب به زبان Go (احراز هویت، داشبورد، تنظیمات) |
| `systemd/psi-tunnel@.service` | یک قالب سرویس systemd که برای هر منطقه به‌صورت `psi-tunnel@<name>` نمونه‌سازی می‌شود |
| `systemd/psi-panel.service` | سرویس systemd مخصوص خودِ پنل |

روی سرور، همه‌چیز در `/opt/psi-panel/` قرار دارد:

```
/opt/psi-panel/
├── core/aether              # RegionHop WARP
├── core/xray                # Xray
├── core/ConsoleClient       # باینری ساخته‌شدهٔ Psiphon tunnel-core
├── configs/<name>.json      # تنظیمات تولیدشدهٔ Psiphon برای هر لوکیشن
├── data/<name>/             # پوشهٔ دادهٔ Psiphon مخصوص هر لوکیشن
├── data/tunnels.json        # فهرست لوکیشن‌های پنل
├── panel/psi-panel          # باینری پنل (دانلودشده یا ساخته‌شده)
├── panel/extra-config.json  # تنظیمات دیپلوی Psiphon که شما وارد کرده‌اید
└── VERSION                  # نسخهٔ نصب‌شدهٔ فعلی regionhop
```

## مدل امنیتی

- دسترسی پیش‌فرض محلی است. دسترسی Allowlist یا Public Access با تنظیم صریح هر لوکیشن اعمال می‌شود. دسترسی عمومی بدون احراز هویت تأیید صریح می‌خواهد.
- SOCKS5 علاوه بر TCP، از UDP ASSOCIATE برای UDP، DNS و QUIC روی مسیر بومیِ پشتیبانی‌شدهٔ Psiphon استفاده می‌کند. در صورت عدم پشتیبانی سرور، TCP همچنان کار می‌کند؛ HTTP فقط TCP است. [تنظیمات، آزمون‌ها و محدودیت‌های واقعی پروتکل](README.md#socks5-udp-dns-and-quic).
- قوانین IPv4/IPv6 فقط پورت‌های مدیریت‌شده را کنترل می‌کنند و سیاست فایروال میزبان را دور نمی‌زنند. بررسی‌های تشخیصی قبل از ارسال اعتبارنامه مالکیت سرویس و اتصال را تأیید می‌کنند.
- نام کاربری و رمز SOCKS5/HTTP به‌خودی‌خود رمزنگاری انتقال نیستند. برای دسترسی خارجی، شبکهٔ مورد اعتماد و Allowlist همراه با احراز هویت ترجیح دارد. فایل‌های پیکربندی و بکاپ دارای اعتبارنامه را محرمانه نگه دارید.
- پنل با کاربر غیرمجاز `psipanel` اجرا می‌شود و فقط عملیات مدیریتی مشخص را با sudoers محدود انجام می‌دهد. برای دسترسی غیرمحلی به پنل، HTTPS یا تونل SSH استفاده کنید.

جزئیات به‌روز کنترل دسترسی، مجوزها، حفظ تنظیمات قبلی و بکاپ در [مدل امنیتی راهنمای اصلی](README.md#security-model) آمده است.

## حذف کامل

نصب‌کننده را دوباره اجرا کنید و گزینهٔ **Uninstall everything** را انتخاب
کنید — همهٔ سرویس‌ها متوقف و حذف می‌شوند، `/opt/psi-panel` پاک می‌شود، و
ابزار `psictl`، قانون sudoers، و کاربر سیستمی `psipanel` نیز حذف می‌شوند.

## مجوز

[MIT](LICENSE)؛ بستهٔ Psiphon تابع مجوز GPL-3.0 است. جزئیات و سورس متناظر در [راهنمای اصلی](README.md#license) و [انتشارها](https://github.com/ach1992/regionhop/releases) آمده است.

</div>
