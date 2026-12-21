## Ringkasan Perubahan
<!-- Jelaskan singkat apa yang diubah dan mengapa -->

## Jenis Perubahan
- [ ] `feat` — Fitur baru
- [ ] `fix` — Perbaikan bug
- [ ] `refactor` — Perubahan struktur tanpa mengubah perilaku
- [ ] `docs` — Dokumentasi
- [ ] `chore` / `ci` — Konfigurasi, skrip, atau CI
- [ ] `test` — Penambahan/pembaruan test

## Isu Terkait
<!-- Contoh: Closes #12 -->

## Checklist
- [ ] Perubahan fokus pada satu tujuan dan sudah direview ulang.
- [ ] `gofmt` bersih dan `go vet ./...` lulus.
- [ ] Unit test (`make test`) lulus; perubahan penting dilengkapi test.
- [ ] Jika mengubah `*.templ`, CSS, atau JS: `make generated-check` dan `make frontend-check` sudah dijalankan.
- [ ] Jika mengubah `deploy/scripts/*.sh`: `make verify-scripts` lulus dan bit executable (`+x`) sesuai.
- [ ] Jika menambah migrasi di `migrations/`: file migrasi lama tidak diubah, `Up`/`Down` teruji, serta [docs/deployment.md](docs/deployment.md) dan [README.md](README.md) diperbarui.
- [ ] Tidak ada kredensial, API key, file `.env`, atau data pribadi nyata di dalam diff.

## Catatan Pengujian
<!-- Perintah/skenario yang sudah diuji dan hasilnya -->
