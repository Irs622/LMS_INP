# Kebijakan Keamanan — INPARTNER LMS

Dokumen ini menjelaskan cara melaporkan kerentanan keamanan pada **INPARTNER LMS** (**PT Inpartner Optima Integra**) secara aman dan bertanggung jawab.

## Versi yang Didukung

Pembaruan dan perbaikan keamanan hanya diberikan untuk:

| Versi / Branch | Didukung |
|---|---|
| `main` (rilis terbaru) | Ya |
| Branch / rilis lama | Tidak |

## Melaporkan Kerentanan

**Jangan** membuat Issue publik, diskusi publik, atau Pull Request untuk melaporkan celah keamanan.

Gunakan salah satu jalur privat berikut:
1. **GitHub Private Vulnerability Reporting** (tab **Security → Advisories → Report a vulnerability** pada repositori ini), atau
2. Hubungi langsung **tim engineering / penanggung jawab keamanan internal PT Inpartner Optima Integra** melalui kanal komunikasi internal resmi perusahaan.

### Informasi yang Perlu Disertakan

Agar laporan dapat diverifikasi dan ditangani dengan cepat, sertakan:
- Deskripsi singkat kerentanan dan potensi dampaknya.
- Endpoint, file, atau modul yang terdampak.
- Langkah reproduksi (*proof of concept*) yang aman dan minimal.
- Versi/commit yang diuji serta role akun yang digunakan (tanpa menyertakan data pribadi pengguna asli).

## Aturan Pengujian yang Diizinkan

- Lakukan pengujian hanya pada lingkungan lokal/staging yang memang diizinkan, bukan terhadap layanan production tanpa persetujuan tertulis.
- Jangan mengakses, mengubah, atau mengunduh data pengguna lain.
- Jangan melakukan serangan Denial of Service (DoS), brute-force massal, atau rekayasa sosial terhadap tim perusahaan.

## Penanganan Laporan

- Tim akan mengonfirmasi penerimaan laporan secepat mungkin melalui kanal privat yang sama.
- Perbaikan keamanan akan diprioritaskan, diuji melalui CI (termasuk suite integrasi dan pemeriksaan dependensi `govulncheck` / `npm audit`), dan dirilis ke `main` sebelum detail teknis dibagikan secara internal.
- Mohon jaga kerahasiaan detail kerentanan hingga perbaikan selesai diterapkan.

## Ringkasan Kontrol Keamanan Repositori

Beberapa prinsip keamanan yang wajib dijaga oleh setiap kontributor:
- **Autentikasi & Sesi:** Argon2id, session berbasis PostgreSQL, cookie `HttpOnly` / `SameSite=Lax` / `Secure` + prefix `__Host-` di production.
- **Otorisasi & CSRF:** Pemeriksaan RBAC di sisi backend, `CrossOriginProtection` + synchronizer CSRF token.
- **Integritas Data & Audit:** Composite FK pada relasi lintas-kursus/asesmen, audit log append-only (`hash chain v2` + trigger larangan `UPDATE`/`DELETE`/`TRUNCATE`), serta pemisahan role database least-privilege (`inpartner_migrate`, `inpartner_app`, `inpartner_backup`).
- **Upload & File:** Validasi berbasis *magic bytes*, penyimpanan di luar web root publik, dan pratinjau/unduhan terotorisasi.
- **Operasional:** Backup terenkripsi AEAD (AES-256-GCM) dengan verifikasi checksum, serta tidak ada secret di repositori atau log akses (`/verify` menggunakan `access_log off` di Nginx).
