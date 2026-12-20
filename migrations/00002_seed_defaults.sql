-- +goose Up
-- +goose StatementBegin

INSERT INTO roles (code, name, description) VALUES
    ('super_admin', 'Super Admin', 'Akses penuh seluruh sistem termasuk manajemen role, pengaturan sistem, dan akun Super Admin.'),
    ('learning_admin', 'Admin Pembelajaran', 'Mengelola user non-Super Admin, persetujuan registrasi eksternal, course, jadwal, enrollment, sertifikat, dan laporan.'),
    ('instructor', 'Instruktur', 'Mengelola materi, assessment, absensi, serta memantau progres peserta pada course yang ditugaskan.'),
    ('learner', 'Peserta', 'Mengakses katalog, materi pelatihan, assessment, progres belajar, dan sertifikat pribadi.')
ON CONFLICT (code) DO NOTHING;

INSERT INTO system_settings (key, value, description) VALUES
    ('org_name', 'PT Inpartner Optima Integra', 'Nama resmi organisasi yang tampil di UI dan sertifikat.'),
    ('app_name', 'INPARTNER LMS', 'Nama aplikasi yang tampil di header dan metadata halaman.'),
    ('certificate_number_prefix', 'INP/CERT', 'Prefix format nomor sertifikat (<PREFIX>/YYYY/00001).'),
    ('certificate_signatory_name', 'Direktur PT Inpartner Optima Integra', 'Nama pejabat penandatangan default pada sertifikat PDF.'),
    ('certificate_signatory_title', 'Direktur', 'Jabatan penandatangan default pada sertifikat PDF.'),
    ('max_upload_size_mb', '10', 'Batas ukuran maksimum file materi yang diunggah dalam MB.')
ON CONFLICT (key) DO NOTHING;

-- +goose StatementEnd

-- +goose Down
-- Destructive-down guard: refuses while unrecoverable data exists unless
-- the operator acknowledged this exact migration in system_settings
-- (allow_destructive_migration_down='00002'); the ack row is consumed.
-- +goose StatementBegin
DO $$
BEGIN
    IF (EXISTS (SELECT 1 FROM users) OR EXISTS (SELECT 1 FROM user_roles))
       AND NOT EXISTS (SELECT 1 FROM system_settings
                       WHERE key = 'allow_destructive_migration_down' AND value = '00002') THEN
        RAISE EXCEPTION 'refusing down 00002: deletes seeded roles/settings while users exist. Acknowledge via system_settings allow_destructive_migration_down=00002 (row is consumed), or roll forward / restore a backup instead.';
    END IF;
    DELETE FROM system_settings
    WHERE key = 'allow_destructive_migration_down' AND value = '00002';
END $$;
-- +goose StatementEnd

-- +goose StatementBegin

DELETE FROM system_settings
WHERE key IN (
    'org_name',
    'app_name',
    'certificate_number_prefix',
    'certificate_signatory_name',
    'certificate_signatory_title',
    'max_upload_size_mb'
);

DELETE FROM roles
WHERE code IN ('super_admin', 'learning_admin', 'instructor', 'learner');

-- +goose StatementEnd
