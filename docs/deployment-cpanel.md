# Deployment di Server Bersama (cPanel/Apache)

Pelengkap [deployment.md](deployment.md) untuk server yang port 80/443-nya sudah dipegang Apache dan sudah menjalankan project lain. Dokumen ini hanya memuat **perbedaannya**; langkah yang tidak disebut di sini tetap mengikuti `deployment.md`, termasuk gate restore drill (ADR-002).

Repo ini publik. Jangan menulis IP, domain project lain, atau kredensial server di sini; ganti `<...>` langsung di server.

## Aturan utama

- Jangan mengubah, me-restart, atau menghapus milik project lain.
- Selalu `httpd -t` sebelum reload, dan pakai **reload**, bukan restart. Config yang rusak menjatuhkan semua situs di server.
- Jangan memasang Nginx: port 80/443 sudah dipakai.

## Yang diganti atau dilewati

| `deployment.md` | Di server bersama |
| :--- | :--- |
| §1 `apt upgrade -y` | Lewati. Pasang paket yang kurang saja, dan simulasikan dulu (lihat langkah 2). |
| §1 `ufw enable`, `fail2ban` | Lewati. Pakai firewall yang sudah ada di server. Port LMS dan PostgreSQL hanya loopback, jadi tidak ada port baru yang perlu dibuka. |
| §1 paket `nginx`, `python3-certbot-nginx` | Lewati. |
| §5 Nginx + TLS | Diganti langkah 4 dan 5 di bawah. |
| §9 `nginx -t`, OCSP stapling | Diganti `httpd -t`. Let's Encrypt sudah menghentikan layanan OCSP, jadi stapling tidak berlaku untuk sertifikatnya. |

## 1. Periksa server (hanya membaca)

```bash
ss -tlnp | grep -E ':(8080|5432)\b' || echo "port 8080 dan 5432 kosong"
id inpartner-lms 2>&1                # harus belum ada
httpd -S 2>&1 | grep 'default server' | sort   # simpan: IP vhost lain dan situs default
httpd -M 2>/dev/null | grep -E 'proxy_http|headers|rewrite|setenvif|ssl'
free -h; df -h /
```

Jika 8080 sudah dipakai, pilih port loopback lain dan samakan di **empat** tempat: `APP_ADDR` (`env`), `MONITOR_HEALTH_URL` (`backup.env`), `ProxyPass`/`ProxyPassReverse` (vhost), dan `INPARTNER_HEALTH_URL` saat menjalankan `deploy-release.sh` atau `rollback.sh`.

## 2. Paket dan user terpisah

```bash
# Simulasi: pastikan tidak ada baris "Remv" dan tidak ada paket lain yang ikut di-upgrade.
apt-get -s install --no-install-recommends postgresql-16 | grep -E '^(Inst|Remv)|upgraded'
sudo apt-get install -y --no-install-recommends postgresql-16

sudo useradd --system --user-group --home-dir /opt/inpartner-lms --shell /usr/sbin/nologin inpartner-lms
id inpartner-lms                     # hanya boleh punya grup inpartner-lms
```

LMS memakai user sendiri, `inpartner-lms`, walau server sudah punya user bernama mirip. User yang sama berarti aplikasi lain bisa membaca kredensial database, kunci backup, dan berkas peserta. Unit systemd dan semua script sudah memakai nama ini secara default.

Lanjutkan `deployment.md` §2 sampai §4 (database, direktori, tiga file env, rilis pertama). Ganti `lms.inpartner.co.id` dengan host LMS di **ketiga** file env.

Timezone server tidak perlu diubah; aplikasi dan timer backup sudah memakai WIB.

Lalu buktikan pemisahannya dengan user project lain (hasilnya harus `selesai` saja):

```bash
for u in <user-project-lain> nobody; do
  for p in /etc/inpartner-lms/env /etc/inpartner-lms/migrate.env /etc/inpartner-lms/backup.key /var/lib/inpartner-lms/storage; do
    sudo -u "$u" test -r "$p" && echo "BOCOR: $u bisa membaca $p"
  done
done; echo selesai
```

## 3. Jalankan aplikasi di loopback dulu

Pasang unit systemd seperti `deployment.md` §5, lalu pastikan sehat sebelum menyentuh Apache:

```bash
curl -fsS http://127.0.0.1:8080/healthz
```

## 4. Vhost Apache

DNS domain LMS harus sudah mengarah ke server. Isi `<host-lms>` dan `<ip-vhost>`; IP-nya harus sama dengan yang tampil di `httpd -S` untuk situs lain (bisa berupa IP privat bila server di belakang NAT).

```bash
sudo mkdir -p /var/www/certbot
sudo cp -a /etc/apache2/conf.d /root/apache-conf.d.bak-$(date +%Y%m%d%H%M%S)

sed -e 's|^Define INPARTNER_LMS_HOST .*|Define INPARTNER_LMS_HOST <host-lms>|' \
    -e 's|^Define INPARTNER_LMS_ADDR .*|Define INPARTNER_LMS_ADDR <ip-vhost>|' \
    deploy/apache/inpartner-lms.conf | sudo tee /etc/apache2/conf.d/includes/inpartner-lms.conf >/dev/null

# Dibaca SETELAH situs lain, supaya LMS tidak menjadi situs default server.
echo 'Include "/etc/apache2/conf.d/includes/inpartner-lms.conf"' | sudo tee -a /etc/apache2/conf.d/includes/post_virtualhost_2.conf

sudo httpd -t && sudo systemctl reload httpd
httpd -S 2>&1 | grep 'default server' | sort   # harus sama dengan langkah 1
httpd -S 2>&1 | grep '<host-lms>'
```

Jika `httpd -t` gagal, hapus baris `Include` tadi sebelum melakukan apa pun yang lain.

Sebelum ada sertifikat, vhost ini hanya melayani tantangan ACME di port 80 dan menjawab 503 untuk yang lain.

## 5. Sertifikat

```bash
sudo certbot certonly --webroot -w /var/www/certbot -d <host-lms> \
  --deploy-hook 'install -m 0644 "$RENEWED_LINEAGE/fullchain.pem" /etc/inpartner-lms/tls-fullchain.pem && systemctl reload httpd'
sudo httpd -t && sudo systemctl reload httpd    # vhost 443 aktif setelah sertifikat ada
sudo certbot renew --dry-run --cert-name <host-lms>
```

Folder sertifikat certbot hanya terbaca root, jadi hook di atas menyalin sertifikatnya (bagian publik saja, bukan private key) untuk monitor. Setel di `backup.env`:

```
MONITOR_TLS_CERT_FILE=/etc/inpartner-lms/tls-fullchain.pem
```

Rotasi log vhost ini, karena cPanel tidak mengurus log buatan sendiri:

```bash
sudo tee /etc/logrotate.d/inpartner-lms >/dev/null <<'EOF'
/etc/apache2/logs/inpartner-lms-access_log /etc/apache2/logs/inpartner-lms-error_log {
    weekly
    rotate 8
    compress
    missingok
    notifempty
    copytruncate
}
EOF
sudo logrotate --debug /etc/logrotate.d/inpartner-lms
```

## 6. Pemeriksaan setelah aktif

```bash
curl -sI  https://<host-lms>/ | head -1
curl -so /dev/null -w '%{http_code}\n' https://<host-lms>/healthz     # dari luar server: 403
curl -so /dev/null -w '%{http_code}\n' https://<host-lms>/verify/PROBE-TOKEN-LOG
sudo grep -rlF PROBE-TOKEN-LOG /etc/apache2/logs/ || echo "token tidak masuk log"
```

Pastikan backup dan monitor benar-benar jalan lewat systemd, bukan hanya timernya aktif:

```bash
sudo systemctl start inpartner-lms-backup.service  && echo "backup ok"
sudo systemctl start inpartner-lms-monitor.service && echo "monitor ok"
```

Buka juga setiap situs lain di server dan pastikan tampil seperti sebelumnya.

**ModSecurity** dimatikan khusus untuk vhost LMS: audit log-nya akan mencatat token verifikasi, dan batas ukuran body-nya lebih kecil dari batas unggah LMS. CSRF, pembatasan percobaan login, pembatasan per pengguna, dan validasi unggahan dikerjakan aplikasi. Situs lain tidak terpengaruh.

**Kapasitas:** pada `mpm_prefork` setiap koneksi memakai satu proses, dan batasnya (`MaxRequestWorkers`) dibagi dengan semua situs. Jalankan uji beban di `deployment.md` §5 sebelum kelas besar, di luar jam pakai project lain.

## Melepas LMS dari Apache

```bash
sudo sed -i '\|includes/inpartner-lms.conf|d' /etc/apache2/conf.d/includes/post_virtualhost_2.conf
sudo httpd -t && sudo systemctl reload httpd
```
