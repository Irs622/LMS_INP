# Panduan Kontribusi — INPARTNER LMS

Terima kasih telah berkontribusi pada **INPARTNER LMS** (**PT Inpartner Optima Integra**). Ikuti panduan ini agar perubahan mudah direview, aman, dan lolos CI sejak percobaan pertama.

## 1. Menyiapkan Lingkungan Lokal

Prasyarat: Go (sesuai versi di `go.mod`), Docker, dan Node.js.

```bash
cp .env.example .env
make db-up
make migrate-up
make seed
make dev
```

Lihat [README.md](README.md) untuk daftar lengkap perintah pengembangan.

## 2. Alur Branch & Commit

- Buat branch dari `main` dengan penamaan deskriptif:
  - `feat/<nama-fitur>` — fitur baru
  - `fix/<nama-perbaikan>` — perbaikan bug
  - `refactor/<cakupan>` — perubahan struktur tanpa mengubah perilaku
  - `docs/<topik>` — pembaruan dokumentasi
  - `chore/<tugas>` — konfigurasi, CI, atau perawatan rutin
- Gunakan format **Conventional Commits** yang ringkas dan jelas (contoh: `feat(profile): add avatar upload`, `fix(ci): pin runners to ubuntu-24.04`).
- Hindari commit file hasil build lokal (`bin/`), `.env`, file backup (`*.enc`, `*.key`), atau perubahan yang tidak terkait dengan tujuan PR.

## 3. Aturan Teknis Penting

### File Hasil Generate (`templ`, CSS, HTMX)
Jika mengubah file `*.templ` atau `web/styles/input.css`, jalankan kembali:

```bash
go tool templ generate
npm run build:assets
```

CI memeriksa drift melalui `make generated-check`.

### Migrasi Database (Goose)
- Tambahkan file migrasi baru di `migrations/` dengan nomor urut berikutnya (`00013_...sql`). **Jangan mengubah file migrasi yang sudah diterapkan di `main`.**
- Pastikan bagian `-- +goose Up` dan `-- +goose Down` konsisten dan aman; catat dampaknya di [docs/deployment.md](docs/deployment.md) jika ada perubahan skema/rollback penting.
- Jika menambahkan `INSERT` contoh di workflow CI atau seed script, sesuaikan dengan seluruh constraint dan composite FK terbaru.

### Skrip Operasional (`deploy/scripts/`)
- Pastikan skrip yang dieksekusi langsung memiliki bit executable (`chmod +x` / `100755` di git). File pustaka yang hanya di-`source` (seperti `env-lib.sh`) tetap `100644`.
- Baca file environment melalui helper aman `env-lib.sh` (`load_env_file`), bukan `source`.
- Jangan menaruh secret/password di argumen CLI (`argv`).

## 4. Pemeriksaan Wajib Sebelum Membuka PR

Jalankan pemeriksaan berikut secara lokal sesuai cakupan perubahan:

```bash
make gofmt-check         # atau: gofmt -w .
go vet ./...
make test                # unit test (tanpa database)
make frontend-check      # jika mengubah JS, templ, atau CSS
make verify-scripts      # jika mengubah deploy/scripts/*.sh
make generated-check     # jika mengubah templ, CSS, atau HTMX
```

Jika lingkungan memiliki database khusus test (nama database **wajib** berakhiran `_test`):

```bash
TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable make test-integration
```

> **Jangan** mengarahkan `TEST_DATABASE_URL` ke database development bersama, staging, atau production.

## 5. Checklist Pull Request

- [ ] Perubahan fokus pada satu tujuan dan disertai deskripsi singkat.
- [ ] Perubahan kode penting dilengkapi unit test / integration test yang relevan.
- [ ] Tidak ada kredensial, API key, file `.env`, atau data pribadi nyata di dalam diff.
- [ ] Seluruh file Go sudah terformat (`gofmt`) dan file hasil generate sinkron.
- [ ] Jika ada migrasi baru, dokumentasi di [docs/deployment.md](docs/deployment.md) dan [README.md](README.md) sudah diperbarui.
- [ ] Seluruh check CI hijau sebelum merge.

## 6. Pelaporan Kerentanan Keamanan

Jangan melaporkan celah keamanan melalui Issue publik atau Pull Request. Ikuti prosedur pada [SECURITY.md](SECURITY.md).
