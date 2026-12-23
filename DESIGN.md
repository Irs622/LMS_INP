# DESIGN.md: Sistem Desain INPARTNER LMS

Dokumen ini menetapkan arah visual, token warna, tipografi, tata letak responsif, serta nada bahasa antarmuka untuk **INPARTNER LMS** (**PT Inpartner Optima Integra**). Seluruh templat Templ, komponen HTMX, skrip klien, dan stylesheet Tailwind/daisyUI merujuk pada sistem desain ini.

Dial: ENERGY 2 / RHYTHM 2 / MOTION 2

---

## 1. Identitas & Karakter Produk

- **Pembacaan Desain:** Portal pembelajaran korporat dan mitra eksternal untuk PT Inpartner Optima Integra dengan karakter **Biru INPARTNER** yang cerah di permukaan kerja dan tegas di blok aksen navy.
- **Karakter Visual:** Kanvas terang bersih (`#FFFFFF` & `#EFF9FF`) dengan **Biru Utama INPARTNER** (`#095CC3`), aksen terpilih (`#064F95`), bidang penekanan **Biru Navy Gelap** (`#0C2949`), sorotan **Biru Langit** (`#DFF1FE` & `#84CFFF`), serta aksen **Emas Sertifikasi** (`#C49A55` / `#E4D1B2`) khusus pada bingkai sertifikat.
- **Tema Bawaan:** Mode terang tetap (*light corporate*) untuk keterbacaan materi, katalog kursus, studi kasus, dan verifikasi sertifikat, disertai blok gelap terarah (`#0C2949`) pada latihan studi kasus. Footer terang `#DFF1FE` berbatas `#BFD9F0`.
- **Motif Identitas (*Identity Motif*):** Header terang `#EFF9FF` berbatas halus `#D8E7F4` dengan penanda bawah biru aktif (`3px`, `#095CC3`), dipadukan penekanan frasa editorial serif berwarna biru (`#095CC3` di bidang terang, `#84CFFF` di bidang gelap).

### Tiga Dial & Lima Pengungkit (*Liveliness Levers*)

| Dial | Nilai | Implementasi Nyata |
|---|---|---|
| **ENERGY** | `2` (Seimbang) | Header terang `#EFF9FF` yang ramah dan profesional, hero dengan foto suasana belajar (asal-usul foto belum dikonfirmasi pemilik produk, jadi jangan diberi keterangan sebagai acara INPARTNER sungguhan), serta kontras jelas antara seksi putih, tint biru `#DFF1FE`, dan navy `#0C2949`. |
| **RHYTHM** | `2` (Terstruktur dengan Variasi) | Komposisi bervariasi per fungsi seksi: hero split dengan masking visual kanan, katalog master-detail, latihan studi kasus interaktif di bidang gelap, alur 4 langkah dengan foto, serta verifikasi sertifikat berdampingan dengan pratinjau QR. |
| **MOTION** | `2` (Hidup tapi tenang) | Sistem motion lokal di `web/styles/input.css` + `web/static/js/anim.js`: token durasi 150/250/450/650ms, page-enter berstagger, scroll-reveal sekali jalan, hero zoom perlahan, zoom tipis (1,03) pada gambar kartu katalog karena seluruh kartu adalah satu tautan, tekan kecil pada tombol, skeleton infinite-scroll, fade gambar lazy. Tanpa CDN/inline style (patuh CSP), konten terlihat tanpa JS, dan `prefers-reduced-motion: reduce` meniadakan durasi **dan delay** sehingga tidak ada konten tak terlihat sesaat. |

1. **Satu Titik Fokus per Layar:** Setiap bagian beranda dan halaman internal memiliki satu aksi utama yang jelas (`Jelajahi kursus`, `Periksa jawaban`, `Cek sertifikat`, `Masuk`).
2. **Kontras Hierarki:** Membedakan blok utama, sub-keterangan, dan metadata melalui kombinasi ukuran fluid, warna tinta (`#0C2949`, `#305473`, `#506981`), dan bidang latar bergantian.
3. **Ruang Putih Struktural:** Padding lega (`max-w-[1392px]`, `px-4 sm:px-8 lg:px-16`) menjaga keterbacaan tanpa menumpuk batas kotak.
4. **Aksen Terkontrol:** Emas (`#C49A55` / `#E4D1B2`) hanya dipakai pada bingkai dan garis resmi sertifikat, sedangkan warna biru INPARTNER mendominasi navigasi, tab aktif, dan tombol aksi.
5. **Motif Identitas Konsisten:** Logo geometris biru INPARTNER dan pasangan judul dua-warna (`INPARTNER` navy + `LMS` biru) menjaga konsistensi antara beranda, dashboard, dan sertifikat PDF.

---

## 2. Palet Warna & Token CSS (Terverifikasi WCAG AA)

Token yang sama dideklarasikan sebagai warna tema Tailwind (`@theme` di `web/styles/input.css`): utilitas `text-inp-ink`, `bg-inp-sky-50`, `border-inp-border`, `bg-inp-blue`, dst. Template dan JS **tidak** memakai kelas hex arbitrer (`text-[#0C2949]`); hex hanya tinggal di definisi token, atribut SVG, dan dokumen ini.

```css
:root {
  /* Warna Inti Biru INPARTNER (Figma Spec) */
  --inp-navy-950: #081d35;
  --inp-navy-900: #0c2949; /* Deep Navy: teks judul utama, blok gelap latihan & footer */
  --inp-blue-800: #064f95; /* Selected Blue: judul item terpilih, hover CTA utama */
  --inp-blue-700: #095cc3; /* Primary Blue: CTA utama, tautan aktif, serif accent, focus ring */
  --inp-sky-300: #84cfff;  /* Sky Accent: teks aksen & judul serif di atas #0C2949 */
  --inp-sky-100: #dff1fe;  /* Sky Tint: sorotan item aktif, seksi cara belajar, panel sertifikat */
  --inp-sky-50:  #eff9ff;  /* Light Nav Surface: latar header & hero tint */

  /* Alias kompatibilitas komponen */
  --inp-blue-100: #dff1fe;
  --inp-blue-200: #d8e7f4;

  /* Aksen Sertifikasi */
  --inp-gold-500: #c49a55; /* Garis bingkai bagian dalam & bawah sertifikat */
  --inp-gold-200: #e4d1b2; /* Garis pemisah halus di dalam kartu sertifikat */
  --inp-gold-300: #e4d1b2;
  --inp-gold-700: #8a5e08;
  --inp-gold-800: #7a5205;
  --inp-gold-50:  #fdf6e3;

  /* Netral Kanvas & Teks */
  --inp-bg-canvas:   #f0f4f9; /* Kanvas halaman interior */
  --inp-bg-surface:  #ffffff; /* Permukaan kartu, tabel, form */
  --inp-bg-subtle:   #eff9ff; /* Latar halus selang-seling & blok info */
  --inp-ink-primary: #0c2949; /* Teks judul & utama */
  --inp-ink-body:    #305473; /* Teks isi, navigasi non-aktif, deskripsi */
  --inp-ink-muted:   #506981; /* Label sekunder, metadata, petunjuk input */
  --inp-border:      #d8e7f4; /* Pembatas kartu, tab, & baris tabel */
  --inp-border-alt:  #cad5e2; /* Pembatas elemen sekunder */
  --inp-border-ui:   #7a8fa8; /* Batas input formulir (memenuhi >= 3.0:1 non-text contrast) */

  /* Status Semantik */
  --inp-success-fg: #14532d;
  --inp-success-bg: #ecfdf3;
  --inp-danger-fg:  #991b1b;
  --inp-danger-bg:  #fef2f2;
}
```

### Matriks Kontras WCAG 2.2 (Terukur)

| Pasangan Warna | Rasio | Standar Minimum | Status |
|---|---|---|---|
| `#0C2949` di atas `#EFF9FF` (merek & teks di header) | `13.76:1` | `4.5:1` | Lulus AAA |
| `#095CC3` di atas `#EFF9FF` (nav aktif & aksen di header) | `5.90:1` | `4.5:1` | Lulus AA |
| `#305473` di atas `#EFF9FF` (tautan navigasi di header) | `7.44:1` | `4.5:1` | Lulus AAA |
| `#506981` di atas `#EFF9FF` (teks sekunder di header/sky-50) | `5.35:1` | `4.5:1` | Lulus AA |
| `#0C2949` di atas `#FFFFFF` (judul di kartu & seksi putih) | `14.70:1` | `4.5:1` | Lulus AAA |
| `#095CC3` di atas `#FFFFFF` (CTA link & focus ring) | `6.31:1` | `4.5:1` | Lulus AA |
| `#FFFFFF` di atas `#095CC3` (teks putih di tombol biru) | `6.31:1` | `4.5:1` | Lulus AA |
| `#305473` di atas `#FFFFFF` (teks isi di putih) | `7.95:1` | `4.5:1` | Lulus AAA |
| `#506981` di atas `#FFFFFF` (teks sekunder di putih) | `5.71:1` | `4.5:1` | Lulus AA |
| `#064F95` di atas `#DFF1FE` (judul kursus aktif di tint biru) | `7.09:1` | `4.5:1` | Lulus AAA |
| `#305473` di atas `#DFF1FE` (teks isi di tint biru) | `6.87:1` | `4.5:1` | Lulus AA |
| `#506981` di atas `#DFF1FE` (metadata di tint biru) | `4.93:1` | `4.5:1` | Lulus AA |
| `#095CC3` di atas `#DFF1FE` (tautan biru di tint biru) | `5.45:1` | `4.5:1` | Lulus AA |
| `#FFFFFF` di atas `#0C2949` (judul putih di blok gelap/footer) | `14.70:1` | `4.5:1` | Lulus AAA |
| `#84CFFF` di atas `#0C2949` (aksen biru langit di blok gelap) | `8.64:1` | `4.5:1` | Lulus AAA |
| `#DFF1FE` di atas `#0C2949` (deskripsi di blok gelap/footer) | `12.70:1` | `4.5:1` | Lulus AAA |
| `#CAD5E2` di atas `#0C2949` (teks kaki halaman di blok gelap) | `9.89:1` | `4.5:1` | Lulus AAA |
| `#7A5205` di atas `#FDF6E3` (banner tindakan prioritas admin) | `6.41:1` | `4.5:1` | Lulus AA |
| `#14532D` di atas `#ECFDF3` (badge status selesai) | `8.64:1` | `4.5:1` | Lulus AAA |
| `#991B1B` di atas `#FEF2F2` (peringatan error & tombol keluar) | `7.60:1` | `4.5:1` | Lulus AAA |
| `#7A8FA8` batas kontrol di atas `#EFF9FF` (non-teks) | `3.11:1` | `3.0:1` | Lulus UI 1.4.11 |
| `#7A8FA8` batas kontrol di atas `#FFFFFF` (non-teks) | `3.32:1` | `3.0:1` | Lulus UI 1.4.11 |
| `#095CC3` garis aktif & progress bar di atas `#DFF1FE` (non-teks) | `5.45:1` | `3.0:1` | Lulus UI 1.4.11 |

---

## 3. Tipografi (Zero-CDN & Strict CSP)

Header `Content-Security-Policy` hanya mengizinkan sumber `'self'`, jadi font disimpan di `web/static/fonts/` dan ikut di-embed dalam binary. Subset latin, bobot variabel, `font-display: swap`, lisensi SIL OFL 1.1 (berkas lisensi ada di folder yang sama). Font sans di-`preload` di `<head>`; URL-nya harus sama persis dengan `@font-face`.

- **Font Utama (`sans`):** `'Plus Jakarta Sans'` (27 KB), cadangan `system-ui`. Dipilih karena dirancang untuk identitas Jakarta dan mudah dibaca pada ukuran kecil di tabel.
- **Font Editorial Serif (`inp-serif`):** `'Source Serif 4'` (51 KB), cadangan `Georgia`. Untuk frasa penekanan dua-nada pada judul.
- **Font Sertifikat (`inp-cert-serif`):** `Georgia` / `Times New Roman`, pada pratinjau `Sertifikat Penyelesaian`.
- **Font Kode (`inp-mono`):** font mono sistem (`ui-monospace`), khusus nomor sertifikat, kode kursus, dan kode verifikasi. Tidak disertakan karena hanya dipakai untuk potongan pendek.

Label huruf kapital kecil hanya untuk judul kelompok menu navigasi. Tidak ada eyebrow di atas H1. Nomor urut hanya dipakai bila isinya memang berurutan.

---

## 4. Layout Halaman Beranda & Aset Lokal

Seluruh gambar berasal dari aset lokal di `web/static/img/` yang di-embed langsung dalam binary Go (`web/embed.go`):

1. **Header (`#EFF9FF`, tinggi `80px`, `max-w-[1392px]`):** Logo SVG + merek `INPARTNER LMS`, tautan `Beranda`, `Katalog kursus`, `Latihan`, `Cara belajar`, `Verifikasi sertifikat` (untuk publik) atau menu peran + `Kelola` (untuk pengguna masuk), serta tombol mobile `"Menu"` (`< 1024px`).
2. **Hero (`#beranda`):** Gradien `#DFF1FE`/`#EFF9FF` dengan **satu** foto responsif `hero-workshop` (`srcset` 768/1280/1536w; statis di bawah teks pada mobile, full-bleed di belakang teks pada desktop), judul `Dari ruang kelas ke dunia kerja.`, serta tombol `Jelajahi kursus` dan `Coba latihan`.
3. **Pilihan kursus (`#kursus`):** Daftar master-detail interaktif dengan filter `Semua` / `Publik` / `Internal` yang hanya tampil bila ada kursus internal untuk pengunjung itu (tautan ke katalog terfilter tanpa JS; filter di tempat dengan JS), urutkan, dan pratinjau kursus live dari database (thumbnail varian `srcset` atau foto fallback `course-*-400/800.jpg`).
4. **Latihan studi kasus (`#latihan`, `#0C2949`):** 3 topik latihan (`01 AI`, `02 Evaluasi program`, `03 Keuangan`), penghitung progres selesai, pilihan radio, dan umpan balik jawaban langsung di `web/static/js/landing.js`. Gambar kasus AI adalah orang yang memaparkan hasil di depan tim, sesuai isi kasusnya (ringkasan rapat).
5. **Cara belajar (`#cara-belajar`, `#DFF1FE`):** Ilustrasi `how-it-works` (dua orang menaiki tangga buku menuju Jakarta dengan Monas; dipertahankan karena menggambarkan janji hero "dari ruang kelas ke dunia kerja") (`srcset` 768/1200w) berdampingan dengan akordeon 4 langkah `<details>` native (berfungsi tanpa JS, sama seperti FAQ dan contoh hasil verifikasi).
6. **Verifikasi sertifikat (`#verifikasi`, `#FFFFFF`):** Formulir cek sertifikat nyata (`GET /verify?token=...`). Satu kolom menerima nomor, kode, atau tautan verifikasi: nomor dibawa ke formulir `/verify` yang sudah terisi dan meminta nama penerima, kode langsung ke hasil. Lalu pratinjau hasil contoh, kartu sertifikat berbingkai `#0C2949` + `#C49A55`, dan akordeon `Pertanyaan umum`.
7. **Footer (terang `#DFF1FE`, batas `#BFD9F0`):** Kolom merek + `Ikuti Kami` (Instagram/TikTok/LinkedIn/Facebook), `Kontak` (telepon, email, situs, alamat Jakarta & Surabaya), `Pembelajaran`, dan `Akses`; baris bawah hak cipta dan tombol `Kembali ke atas`.

---

## 5. Halaman Katalog Kursus (`/courses`)

- **Keselarasan Token:** Menggunakan kanvas `#EFF9FF` (`--inp-sky-50`), wadah gambar `#DFF1FE` (`--inp-sky-100`), aksen `#095CC3` (`--inp-blue-700`), dan batas komponen interaktif `#7A8FA8` (`--inp-border-ui`, rasio `3.11:1` di atas `#EFF9FF`) agar konsisten dengan palet `DESIGN.md` dan memenuhi WCAG 1.4.11.
- **Interaksi:** Pencarian live ter-debounce 500ms dengan `hx-replace-url` (mengetik tidak membanjiri history), filter/tab/urutan `hx-push-url`, tombol Back selalu meminta halaman segar ke server (HTMX history cache dimatikan, `historyCacheSize: 0`, snapshot lama dibersihkan saat load/logout, dan HTML terautentikasi `Cache-Control: private, no-store`: halaman login tidak pernah muncul lagi dari snapshot sesudah logout di komputer bersama); error partial HTMX (fragment HTML berstatus 4xx/5xx) ter-swap apa adanya dengan fokus dipulihkan ke alert dan `aria-busy` selama request, sedangkan dokumen error penuh/plain-text tidak di-swap ke target fragment, infinite-scroll keyset snapshot (cursor membawa timestamp snapshot + id yang sudah tampil sehingga kartu tidak terduplikasi saat data berubah; kartu yang kuncinya melompat melewati cursor tampil lagi pada muat katalog segar) dengan fallback pagination + tautan "Muat lagi" tanpa JS, satu live region persisten untuk pengumuman hasil filter, dan "Atur ulang filter" benar-benar mereset form.
- **Gambar kartu:** Thumbnail unggahan PNG/JPG dinormalisasi saat upload (orientasi EXIF diterapkan, metadata EXIF/GPS dibuang, lebar maks. 1600px) menjadi JPEG dengan varian 200/400/800/1200w (200w untuk baris showcase 96px agar tidak mengunduh file yang sama dua kali pada ukuran berbeda); lebar intrinsik dikodekan di storage key sehingga deskriptor `srcset` selalu jujur (unggahan 500px tidak mengiklankan 800w). WebP disajikan apa adanya minus chunk EXIF/XMP dengan anggaran upload ketat (maks. 512 KB dan 1600px, divalidasi dari header RIFF tanpa decoder) dan satu kandidat `srcset` selebar intrinsiknya. Gambar beranimasi (APNG/WebP animasi) ditolak. ETag + cache `immutable` pada URL berversi hash; thumbnail lama di-backfill malas (terorientasi/ter-strip) pada request pertama.
- **Alasan Hierarki Grid Seragam (R-14 / R-31):** Seluruh kartu kursus pada grid 3 kolom (`1` kolom mobile, `2` tablet, `3` desktop) memakai tinggi gambar dan struktur seragam karena setiap kursus adalah entitas direktori setara yang dipindai sejajar berdasarkan badge akses, topik, durasi pelajaran, instruktur, dan sisa kursi.
- **Relevansi Ikon Fungsional (R-04):**
  - *Search* (`catalogIconSearch`): menandakan bidang pencarian judul, topik, atau instruktur di bilah filter utama.
  - *Chevron* (`catalogIconChevron`): menandakan kontrol dropdown pemilihan topik dan urutan kursus.
  - *Globe* (`catalogIconGlobe`): menandakan kursus akses publik (`audience = 'all'`).
  - *Lock* (`catalogIconLock`): menandakan kursus akses terbatas internal (`audience = 'internal_only'`).
  - *Clock* (`catalogIconClock`): menyertai label jumlah pelajaran atau status belajar mandiri pada kartu.
  - *Users* (`catalogIconUsers`): menyertai label ketersediaan kuota kursi jadwal pelatihan pada footer kartu.

---

## 6. Workspace Shell & Dashboard Seluruh Role (`/dashboard`)

Seluruh pengguna yang telah masuk (`super_admin`, `learning_admin`, `instructor`, `learner`) menggunakan `workspaceShell` terpadu agar navigasi, tipografi, dan palet warna konsisten dengan halaman beranda dan katalog. Pengunjung anonim tetap menggunakan `siteHeader` + `siteFooter` publik.

### Struktur Shell
- **Sidebar Kiri Desktop (`#workspace-sidebar`, `w-64`, `bg-white`, `border-r border-inp-border`):** Terkunci pada `sticky top-0 h-screen` dengan tombol sembunyikan/tampilkan di topbar; state collapse disimpan di cookie `inpartner_sidebar_collapsed` dan dirender server pada paint pertama (tanpa kedip localStorage), tersinkronisasi untuk keyboard/screen reader. Menu dikelompokkan sesuai role aktif: *Utama*, *Pembelajaran Saya* (learner), *Pengajaran* (instructor), *Operasional Pelatihan* dan *Pengguna & Pengawasan* (admin), serta *Administrasi Sistem* (super admin).
- **Drawer Mobile (`#workspace-mobile-sidebar` dan drawer publik `#mobile-nav-drawer`, `< 1024px`):** Terbuka melalui tombol toggle/Menu, fokus awal jatuh ke tombol `Tutup` (bukan backdrop), dapat ditutup lewat backdrop, tombol `Tutup`, klik tautan, maupun `Escape` dengan pengembalian fokus ke pemicu dan focus trap. Tanpa JS, navigasi mobile tampil sebagai daftar tautan biasa di bawah header.
- **Topbar (`h-16`, `bg-white`, `border-b border-[#D8E7F4]`):** Tombol toggle sidebar (`44x44px`), breadcrumb `Ruang kerja > {title}`, serta dropdown akun (`#workspace-user-menu`, border `#7A8FA8`) berisi inisial `#095CC3`, nama, email, label role utama, tautan profil/ganti sandi/beranda publik, dan tombol keluar (`POST /logout` + CSRF).
- **Kanvas Utama:** Latar `#EFF9FF`, lebar maksimum `max-w-[1360px]`, padding `px-4 sm:px-6 py-5`. Halaman publik (beranda/katalog) memakai kontainer `max-w-[1392px] px-4 sm:px-8 lg:px-16`; katalog untuk pengguna masuk memakai shell workspace yang sama.
- **Header Halaman Interior (`.inp-page-header`) & Kartu (`.inp-surface`):** Satu gaya untuk semua halaman ruang kerja: kartu putih, radius `0.75rem`, padding `20px 24px`, judul `.inp-h1` maksimum `26px`, dan satu frasa `Source Serif 4` biru `#095CC3`. Tanpa gradien, supaya isi halaman lebih menonjol daripada judulnya. Batas tombol outline `#7A8FA8` (`>= 3.11:1`). Blok gelap `.inp-hero-band` hanya untuk halaman pengerjaan asesmen, dengan sisa waktu yang tetap terlihat saat digulir di layar lebar. Aksen emas `#C49A55` hanya untuk sertifikat, sisa waktu, dan peringatan prioritas.
- **Satu tepi kiri:** Isi setiap halaman mulai dari garis yang sama. Formulir dan halaman baca memakai `.inp-form-page`, yang membatasi lebar isi `48rem` tanpa memindahkannya ke tengah. Jarak antarblok selalu `24px`.
- **Tab kursus (`web.CourseTabs`):** Pengaturan, Modul & Materi, Asesmen, Peserta & Jadwal, Sertifikat, dan Laporan adalah satu kelompok. Judul halaman menyebut bagiannya, nama kursus di bawahnya. Jangan menambah deretan tombol antarhalaman di header.
- **Bilah filter (`.inp-filter`):** Dua kolom di HP, satu baris di layar lebar.
- **Aksi baris (`.inp-row-actions`):** Tombol teks biru, merah untuk aksi berisiko. Area sentuh tetap 44px, kotaknya dihilangkan agar tabel tidak penuh garis. Tombol penuh hanya untuk aksi utama halaman.
- **Badge:** Latar lembut dengan teks gelap sewarna. Warna hanya untuk status; kategori dan fakta netral berwarna abu-abu.
- **Komponen bersama:** Paginasi `web.Pager`, deretan angka `web.Figures`, tanggal `web.DateID` / `web.DateTimeID` (nama bulan Indonesia; jangan memakai `Format("02 Jan 2006")`).
- **Penanda Menu Aktif:** Sidebar workspace: latar `#DFF1FE`, teks `#064F95` tebal, `aria-current="page"` (tanpa border kiri). Drawer mobile publik: latar `#DFF1FE`, teks `#064F95` tebal, `border-l-[3px] border-inp-blue`. Nav desktop publik: teks biru + garis bawah 3px. Pemisah tautan footer sidebar (`Verifikasi sertifikat`) memakai `border-t border-inp-border`.

### Alasan Keputusan Desain Dashboard (R-31 & R-14)
- **Band sambutan putih polos:** Hanya sapaan, peran, dan (untuk admin) tombol membuat hal baru. Aksi utama tiap peran berada di blok fokusnya, bukan diulang di sini.
- **Tipografi dua-nada (`Plus Jakarta Sans` + `Source Serif 4` biru):** Mengulang motif editorial beranda pada kalimat sambutan dan judul blok fokus setiap role.
- **Satu fokus per peran:** Admin melihat antrean registrasi, instruktur melihat sesi berikutnya, peserta melihat kursus yang sedang dipelajari. Hanya blok itu yang memakai tombol biru penuh.
- **Angka sebagai strip ringkas (`dashboardFigures`), bukan kartu:** Angka memberi konteks dan tidak bersaing dengan pekerjaan. Tanpa ikon dan tanpa tautan yang mengulang sidebar. Instruktur tanpa kursus tidak melihat deretan angka nol.
- **100% materi bukan berarti lulus:** Bila materi selesai tetapi syarat lain belum, dashboard, Kursus Saya, Progres, dan halaman belajar mengatakannya. Daftar syarat berasal dari `CourseProgressSnapshot.Outstanding()`, jadi selalu sama dengan aturan kelulusan.
- **Aksen emas (`#C49A55` / `#FDF6E3` / `#7A5205`) terbatas:** Hanya digunakan pada sertifikat dan banner tindakan prioritas administrator (PDF sertifikat gagal).
- **Tabel menjadi kartu saat wadahnya sempit (`.inp-table-stack`, container query `< 48rem`):** Yang diukur lebar wadah, bukan layar, karena sidebar terbuka memakan 256px. Setiap sel membawa `data-label` berisi judul kolomnya, sehingga status dan aksi terlihat tanpa geser samping. Tabel baru wajib memakai kelas dan `data-label` ini.
- **Aksi berisiko tersembunyi satu langkah:** Formulir pencabutan sertifikat berada di `<details>` per baris, bukan selalu terbuka.
- **Komposisi asimetris 12 kolom dan daftar bergaris halus (`divide-y`):** Menghindari susunan kartu seragam dan kotak bertumpuk (*nested boxes*), sekaligus mendukung variasi ritme (`RHYTHM 2`) sesuai prioritas kerja tiap role.
- **Data asli & state lengkap (R-17, R-27, R-38):** Seluruh metrik, antrean registrasi, audit log, daftar kursus, jadwal, dan progres materi wajib berasal dari query PostgreSQL nyata dengan tampilan kosong informatif dan banner error inline jika pemuatan gagal.

### Relevansi Fungsional Ikon Workspace (R-04)
- *Dashboard* (`wsIconDashboard`): empat kotak mewakili ringkasan lintas modul.
- *Katalog Kursus* (`wsIconCatalog`): sampul katalog untuk direktori kursus.
- *Kursus Saya* (`wsIconMyCourses`): buku terbuka untuk materi yang sedang dipelajari.
- *Progres Belajar* (`wsIconProgress`): batang bertingkat untuk capaian materi wajib dan kuis.
- *Sertifikat* (`wsIconCertificate`): medali berpita untuk dokumen kelulusan resmi.
- *Kursus Diampu* (`wsIconTeaching`): papan presentasi untuk pengelolaan kelas instruktur.
- *Manajemen Kursus* (`wsIconCoursesManage`): map kursus untuk pengaturan kurikulum dan publikasi.
- *Jadwal & Absensi* (`wsIconSchedule`): kalender untuk sesi pelatihan dan presensi.
- *Pendaftaran Kursus* (`wsIconEnrollment`): lembar daftar untuk kepesertaan kursus.
- *Pengguna* (`wsIconUsers`): siluet akun majemuk untuk pengelolaan user.
- *Persetujuan Registrasi* (`wsIconRegistration`): siluet akun bertanda centang untuk verifikasi pendaftar eksternal.
- *Laporan & CSV* (`wsIconReport`): garis tren untuk analitik kelulusan dan ekspor data.
- *Log Audit* (`wsIconAudit`): jam riwayat untuk jejak aktivitas sistem.
- *Peran & Hak Akses* (`wsIconRoles`): kunci untuk pengaturan hak akses empat role.
- *Pengaturan Sistem* (`wsIconSettings`): bilah pengatur untuk konfigurasi aplikasi.
- *Verifikasi sertifikat* (`wsIconVerify`): perisai centang untuk pemeriksaan keaslian dokumen.
- *Toggle Sidebar* (`wsIconSidebarToggle`): bidang bersekat untuk membuka/menutup navigasi samping.
- *Chevron Breadcrumb & Akun* (`wsIconBreadcrumbChevron`, `wsIconUserChevron`): penanda hierarki lokasi dan pemicu menu profil.

---

## 7. Aturan Kebersihan UI & Copywriting (R-02, R-32, R-38)

- **Dilarang** memakai karakter em dash (`—`) di `.templ`, `.js`, maupun `.go` UI handler.
- **Dilarang** menggeser atau mengangkat elemen saat hover (opsi jawaban, menu, baris daftar, ikon sosial, tombol). Hover cukup mengubah warna. Pengecualian satu-satunya: zoom gambar kartu katalog.
- **Dilarang** memakai atribut `style=`: CSP memblokirnya diam-diam. Bilah progres memakai `<progress>` native.
- **Dilarang** menaruh `<script>` inline atau `onclick=` karena CSP menuntut `script-src 'self'`.
- Seluruh tombol/tautan interaktif minimal berukuran sentuh `44px`, memiliki `cursor: pointer`, dan fokus keyboard `:focus-visible`.
- Contoh sertifikat di beranda dinyatakan jujur sebagai data simulasi pada kartunya; daftar kursus beranda selalu data live (state kosong/error jujur bila belum ada kursus terbit).
- Target sentuh interaktif minimal 44px di semua ukuran layar (kontrol daisyUI dinaikkan di `@layer utilities`; daisyUI 5 berada di layer itu, sehingga penimpaan di `components` tidak berpengaruh), label form tidak pernah placeholder-only, dan zoom gambar kartu hanya aktif pada perangkat dengan hover sungguhan.
- Performa: HTML/JSON ter-gzip (middleware Go + Nginx), aset statis berversi hash persis `immutable` setahun (satu `Cache-Control` dari aplikasi; Nginx tidak menimpanya) dengan ETag/Last-Modified, dan banner error HTMX global tersedia di semua layout termasuk landing.

## 8. Dokumentasi API Internal (`/api/docs`)

Halaman dokumentasi OpenAPI interaktif memakai shell workspace dan token yang sama (tanpa CDN/Swagger UI eksternal; spesifikasi `GET /api/openapi.yaml` dapat diimpor ke Swagger UI oleh admin). Halaman ini hanya untuk `super_admin`/`learning_admin` dan nonaktif default di production (`API_DOCS_ENABLED=false`, lihat ADR-011); tidak ada permukaan desain publik baru dari API internal.
