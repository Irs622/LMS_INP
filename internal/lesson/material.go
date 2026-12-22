package lesson

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"

	"github.com/jackc/pgx/v5"
)

// MaxUploadBytes reads max_upload_size_mb from system_settings, defaulting to 10 MiB.
func (s *Service) MaxUploadBytes(ctx context.Context) int64 {
	const fallback int64 = 10 << 20
	var val string
	if err := s.pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'max_upload_size_mb'`).Scan(&val); err != nil {
		slog.Warn("read max_upload_size_mb failed, using fallback", "error", err)
		return fallback
	}
	mb, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
	if err != nil || mb <= 0 || mb > 50 {
		slog.Warn("max_upload_size_mb setting invalid, using fallback", "value", val)
		return fallback
	}
	return mb << 20
}

// Upload bounds: explicit limits so a hostile or accidental giant
// filename/title never reaches the database or a Content-Disposition header.
// Per-course and per-user quotas prevent repeated valid uploads from filling disk.
const (
	MaxMaterialTitleRunes    = 200
	MaxMaterialFilenameBytes = 255
	MaxCourseMaterialFiles   = 200
	MaxCourseMaterialBytes   = 500 << 20 // 500 MiB per course
	MaxUserMaterialBytes     = 1 << 30   // 1 GiB total per uploader
)

var uploadSem = make(chan struct{}, 4)

func checkUploadQuota(courseFiles int, courseBytes, userBytes, addBytes int64) error {
	if courseFiles >= MaxCourseMaterialFiles {
		return fmt.Errorf("%w: kuota jumlah berkas materi kursus tercapai (maks. %d berkas)", ErrValidation, MaxCourseMaterialFiles)
	}
	if courseBytes+addBytes > MaxCourseMaterialBytes {
		return fmt.Errorf("%w: kuota penyimpanan materi kursus tercapai (maks. 500 MB)", ErrValidation)
	}
	if userBytes+addBytes > MaxUserMaterialBytes {
		return fmt.Errorf("%w: kuota total unggahan pengguna tercapai (maks. 1 GB)", ErrValidation)
	}
	return nil
}

func cleanMaterialTitle(title, originalFilename string) (string, string, error) {
	safeOrig := filepath.Base(strings.TrimSpace(originalFilename))
	if safeOrig == "." || safeOrig == "/" || safeOrig == "" {
		return "", "", fmt.Errorf("%w: nama file materi tidak valid", ErrValidation)
	}
	if len(safeOrig) > MaxMaterialFilenameBytes {
		return "", "", fmt.Errorf("%w: nama file melebihi %d byte", ErrValidation, MaxMaterialFilenameBytes)
	}
	for _, r := range safeOrig {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("%w: nama file mengandung karakter kontrol", ErrValidation)
		}
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = safeOrig
	}
	if utf8.RuneCountInString(cleanTitle) > MaxMaterialTitleRunes {
		return "", "", fmt.Errorf("%w: judul materi melebihi %d karakter", ErrValidation, MaxMaterialTitleRunes)
	}
	for _, r := range cleanTitle {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("%w: judul materi mengandung karakter kontrol", ErrValidation)
		}
	}
	return cleanTitle, safeOrig, nil
}

// UploadMaterial is the in-memory convenience wrapper (tests, small files).
// The HTTP path uses UploadMaterialStream so a 50 MiB material is never
// held in RAM.
func (s *Service) UploadMaterial(ctx context.Context, actorID, lessonID int64, title, originalFilename string, data []byte, ip string) (int64, error) {
	return s.UploadMaterialStream(ctx, actorID, lessonID, title, originalFilename, bytes.NewReader(data), ip)
}

// UploadMaterialStream validates and stores a material by streaming: the
// upload is spooled to a temp file with a hard size cap, validated from
// disk (magic bytes + OOXML structure), then streamed into storage. Peak
// memory is bounded by copy buffers, not by the file size.
func (s *Service) UploadMaterialStream(ctx context.Context, actorID, lessonID int64, title, originalFilename string, r io.Reader, ip string) (int64, error) {
	maxBytes := s.MaxUploadBytes(ctx)
	cleanTitle, safeOrig, err := cleanMaterialTitle(title, originalFilename)
	if err != nil {
		return 0, err
	}

	// Authorize for THIS lesson's course before spooling up to 50 MiB to
	// a temp file; the in-transaction recheck below still closes the
	// race with instructor removal.
	var courseID int64
	if err := s.pool.QueryRow(ctx, `
		SELECT cm.course_id FROM lessons l
		JOIN course_modules cm ON cm.id = l.module_id
		WHERE l.id = $1
	`, lessonID).Scan(&courseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("lookup lesson course for upload: %w", err)
	}
	if err := ensureCanManagePool(ctx, s.pool, actorID, courseID); err != nil {
		return 0, err
	}

	select {
	case uploadSem <- struct{}{}:
		defer func() { <-uploadSem }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}

	tmp, err := os.CreateTemp("", "inpartner-upload-*")
	if err != nil {
		return 0, fmt.Errorf("spool upload: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	size, err := io.Copy(tmp, io.LimitReader(r, maxBytes+1))
	if err != nil {
		tmp.Close()
		return 0, fmt.Errorf("read upload: %w", err)
	}
	if size == 0 {
		tmp.Close()
		return 0, fmt.Errorf("%w: file materi tidak boleh kosong", ErrValidation)
	}
	if size > maxBytes {
		tmp.Close()
		return 0, ErrFileTooLarge
	}
	ext, mimeType, err := validateUploadReaderAt(safeOrig, tmp, size)
	if err != nil {
		tmp.Close()
		return 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return 0, fmt.Errorf("rewind upload spool: %w", err)
	}
	var saveReader io.Reader = tmp
	if ext == ".jpg" || ext == ".png" {
		cleanBytes, err := sanitizeMaterialImage(ext, tmp)
		if err != nil {
			tmp.Close()
			return 0, err
		}
		saveReader = bytes.NewReader(cleanBytes)
	}
	storageKey, sizeBytes, err := s.store.Save(storage.BucketMaterials, ext, saveReader)
	tmp.Close()
	if err != nil {
		return 0, fmt.Errorf("save material file: %w", err)
	}

	var matID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `
			SELECT cm.course_id FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE l.id = $1 FOR SHARE OF l, cm
		`, lessonID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup lesson course for material upload: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		var courseFiles int
		var courseBytes int64
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)::int, COALESCE(SUM(lm.size_bytes), 0)::bigint
			FROM lesson_materials lm
			JOIN lessons l ON l.id = lm.lesson_id
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE cm.course_id = $1
		`, courseID).Scan(&courseFiles, &courseBytes); err != nil {
			return fmt.Errorf("check course material quota: %w", err)
		}
		var userBytes int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(size_bytes), 0)::bigint
			FROM lesson_materials
			WHERE uploaded_by = $1
		`, actorID).Scan(&userBytes); err != nil {
			return fmt.Errorf("check user material quota: %w", err)
		}
		if err := checkUploadQuota(courseFiles, courseBytes, userBytes, sizeBytes); err != nil {
			return err
		}
		const q = `
			INSERT INTO lesson_materials (lesson_id, title, original_filename, storage_key, mime_type, size_bytes, uploaded_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, q, lessonID, cleanTitle, safeOrig, storageKey, mimeType, sizeBytes, actorID).Scan(&matID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("insert lesson material: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson_material.uploaded",
			EntityType:  "lesson_material",
			EntityID:    &matID,
			Metadata:    map[string]any{"lesson_id": lessonID, "size_bytes": sizeBytes},
			IPAddress:   ip,
		})
	})
	if err != nil {
		deleteOrLog(s.store, storageKey)
		return 0, err
	}
	return matID, nil
}

// DeleteMaterial removes a material record and its stored file.
func (s *Service) DeleteMaterial(ctx context.Context, actorID, materialID int64, ip string) (lessonID int64, courseID int64, err error) {
	var storageKey string
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const lookupQ = `
			SELECT lm.lesson_id, cm.course_id, lm.storage_key
			FROM lesson_materials lm
			JOIN lessons l ON l.id = lm.lesson_id
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE lm.id = $1
			FOR UPDATE OF lm
		`
		if err := tx.QueryRow(ctx, lookupQ, materialID).Scan(&lessonID, &courseID, &storageKey); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock material: %w", err)
		}

		if _, err := tx.Exec(ctx, `DELETE FROM lesson_materials WHERE id = $1`, materialID); err != nil {
			return fmt.Errorf("delete material: %w", err)
		}

		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson_material.deleted",
			EntityType:  "lesson_material",
			EntityID:    &materialID,
			Metadata:    map[string]any{"lesson_id": lessonID, "course_id": courseID},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, 0, err
	}
	deleteOrLog(s.store, storageKey)
	return lessonID, courseID, nil
}

// GetMaterialForDownload loads material metadata alongside course/module/lesson publication flags.
func (s *Service) GetMaterialForDownload(ctx context.Context, materialID int64) (MaterialAccessInfo, error) {
	const q = `
		SELECT lm.id, lm.lesson_id, lm.title, lm.original_filename, lm.storage_key, lm.mime_type, lm.size_bytes, lm.created_at,
		       c.id, c.status, c.audience, cm.is_published, l.is_published
		FROM lesson_materials lm
		JOIN lessons l ON l.id = lm.lesson_id
		JOIN course_modules cm ON cm.id = l.module_id
		JOIN courses c ON c.id = cm.course_id
		WHERE lm.id = $1
	`
	var info MaterialAccessInfo
	err := s.pool.QueryRow(ctx, q, materialID).Scan(
		&info.Material.ID, &info.Material.LessonID, &info.Material.Title,
		&info.Material.OriginalFilename, &info.Material.StorageKey, &info.Material.MimeType,
		&info.Material.SizeBytes, &info.Material.CreatedAt,
		&info.CourseID, &info.CourseStatus, &info.CourseAudience, &info.ModulePublished, &info.LessonPublished,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MaterialAccessInfo{}, ErrNotFound
	}
	if err != nil {
		return MaterialAccessInfo{}, fmt.Errorf("get material access info: %w", err)
	}
	return info, nil
}

// HasCompletedAllCourseMaterials reports whether userID has completed the
// course enrollment or finished every published mandatory lesson in courseID.
func (s *Service) HasCompletedAllCourseMaterials(ctx context.Context, userID, courseID int64) (bool, error) {
	const q = `
		SELECT
			e.status = 'completed' AS enrollment_completed,
			(SELECT COUNT(*)
			 FROM lessons l
			 JOIN course_modules cm ON cm.id = l.module_id
			 WHERE cm.course_id = $2
			   AND cm.is_published = TRUE
			   AND l.is_published = TRUE
			   AND l.is_mandatory = TRUE) AS total_mandatory,
			(SELECT COUNT(*)
			 FROM lessons l
			 JOIN course_modules cm ON cm.id = l.module_id
			 JOIN lesson_progress lp ON lp.lesson_id = l.id AND lp.enrollment_id = e.id AND lp.status = 'completed'
			 WHERE cm.course_id = $2
			   AND cm.is_published = TRUE
			   AND l.is_published = TRUE
			   AND l.is_mandatory = TRUE) AS completed_mandatory
		FROM enrollments e
		WHERE e.user_id = $1 AND e.course_id = $2 AND e.status IN ('active', 'completed')
		LIMIT 1
	`
	var (
		enrollmentCompleted bool
		totalMandatory      int
		completedMandatory  int
	)
	err := s.pool.QueryRow(ctx, q, userID, courseID).Scan(&enrollmentCompleted, &totalMandatory, &completedMandatory)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check completed course materials: %w", err)
	}
	if enrollmentCompleted {
		return true, nil
	}
	return totalMandatory > 0 && completedMandatory >= totalMandatory, nil
}

// OpenMaterial opens a stored material stream safely.
func (s *Service) OpenMaterial(storageKey string) (io.ReadCloser, error) {
	return s.store.Open(storageKey)
}

const maxMaterialImageDim = 4096

// sanitizeMaterialImage decodes and re-encodes uploaded JPEG/PNG material
// images to strip EXIF/metadata and trailing polyglot payloads while bounding
// decoded dimensions against decompression bombs.
func sanitizeMaterialImage(ext string, r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read material image: %w", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalidFile
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxMaterialImageDim || cfg.Height > maxMaterialImageDim {
		return nil, fmt.Errorf("%w: dimensi gambar melebihi batas %dx%d piksel", ErrValidation, maxMaterialImageDim, maxMaterialImageDim)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalidFile
	}
	var out bytes.Buffer
	switch ext {
	case ".jpg":
		if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
			return nil, fmt.Errorf("re-encode jpeg material: %w", err)
		}
	case ".png":
		if err := png.Encode(&out, img); err != nil {
			return nil, fmt.Errorf("re-encode png material: %w", err)
		}
	default:
		return nil, ErrInvalidFile
	}
	return out.Bytes(), nil
}

// ValidateAndDetectUpload validates allowlisted extensions and inspects
// magic bytes to prevent spoofed/HTML uploads (in-memory variant).
func ValidateAndDetectUpload(filename string, data []byte) (ext, mimeType string, err error) {
	return validateUploadReaderAt(filename, bytes.NewReader(data), int64(len(data)))
}

func validateUploadReaderAt(filename string, ra io.ReaderAt, size int64) (ext, mimeType string, err error) {
	ext = strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	head := make([]byte, 512)
	n, _ := ra.ReadAt(head, 0)
	detected := http.DetectContentType(head[:n])

	switch ext {
	case ".pdf":
		if detected != "application/pdf" || hasActivePDFContent(ra, size) {
			return "", "", ErrInvalidFile
		}
		return ".pdf", "application/pdf", nil
	case ".docx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "word/document.xml", "wordprocessingml.document.main") {
			return "", "", ErrInvalidFile
		}
		return ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", nil
	case ".pptx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "ppt/presentation.xml", "presentationml.presentation.main") {
			return "", "", ErrInvalidFile
		}
		return ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", nil
	case ".xlsx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "xl/workbook.xml", "spreadsheetml.sheet.main") {
			return "", "", ErrInvalidFile
		}
		return ".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil
	case ".png":
		if detected != "image/png" {
			return "", "", ErrInvalidFile
		}
		return ".png", "image/png", nil
	case ".jpg", ".jpeg":
		if detected != "image/jpeg" {
			return "", "", ErrInvalidFile
		}
		return ".jpg", "image/jpeg", nil
	case ".webp":
		if detected != "image/webp" {
			return "", "", ErrInvalidFile
		}
		return ".webp", "image/webp", nil
	default:
		return "", "", ErrInvalidFile
	}
}

// validateOOXMLZip checks more than entry presence: bounded entry count and
// total uncompressed size (zip-bomb), no absolute/escaping entry names, no
// macro/ActiveX payloads, and [Content_Types].xml must actually declare the
// expected main part content type (a renamed zip with two planted entries
// is not a document).
func validateOOXMLZip(ra io.ReaderAt, size int64, requiredEntry, mainContentType string) bool {
	zr, err := zip.NewReader(ra, size)
	if err != nil || len(zr.File) == 0 || len(zr.File) > 2000 {
		return false
	}
	var totalUncompressed uint64
	// Cap expansion: at most ~20x the archive and 512 MiB absolute.
	expansionCap := uint64(size)*20 + (10 << 20)
	if expansionCap > 512<<20 {
		expansionCap = 512 << 20
	}
	var hasRequired bool
	var contentTypes *zip.File
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
			return false
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return false
			}
		}
		lower := strings.ToLower(name)
		if strings.Contains(lower, "vbaproject") || strings.HasPrefix(lower, "word/macros/") ||
			strings.HasPrefix(lower, "xl/macrosheets/") || strings.Contains(lower, "/activex/") ||
			strings.Contains(lower, "/embeddings/") ||
			strings.HasSuffix(lower, ".bin") && strings.Contains(lower, "macro") {
			return false // macro/ActiveX/OLE payload in a macro-free extension
		}
		if strings.HasSuffix(lower, ".rels") && f.UncompressedSize64 <= 1<<20 {
			rc, err := f.Open()
			if err != nil {
				return false
			}
			relsRaw, err := io.ReadAll(io.LimitReader(rc, (1<<20)+1))
			_ = rc.Close()
			if err != nil || len(relsRaw) > 1<<20 {
				return false
			}
			if bytes.Contains(bytes.ToLower(relsRaw), []byte(`targetmode="external"`)) {
				return false
			}
		}
		totalUncompressed += f.UncompressedSize64
		if totalUncompressed > expansionCap {
			return false
		}
		switch name {
		case "[Content_Types].xml":
			contentTypes = f
		case requiredEntry:
			hasRequired = true
		}
	}
	if !hasRequired || contentTypes == nil || contentTypes.UncompressedSize64 > 1<<20 {
		return false
	}
	rc, err := contentTypes.Open()
	if err != nil {
		return false
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return false
	}
	ct := string(raw)
	return strings.Contains(ct, mainContentType) && strings.Contains(ct, "/"+requiredEntry)
}

var dangerousPDFTokens = [][]byte{
	[]byte("/JavaScript"),
	[]byte("/JS "),
	[]byte("/JS("),
	[]byte("/JS<"),
	[]byte("/JS\n"),
	[]byte("/JS\r"),
	[]byte("/OpenAction"),
	[]byte("/Launch"),
	[]byte("/EmbeddedFile"),
	[]byte("/RichMedia"),
	[]byte("/XFA"),
}

// hasActivePDFContent performs a bounded scan for active/executable PDF
// dictionary actions so uploaded materials cannot deliver scripts or embedded
// payloads to viewers.
func hasActivePDFContent(ra io.ReaderAt, size int64) bool {
	const maxScan = 16 << 20
	scanSize := size
	if scanSize > maxScan {
		scanSize = maxScan
	}
	const chunkSize = 64 << 10
	const overlap = 32
	buf := make([]byte, chunkSize)
	var offset int64
	for offset < scanSize {
		toRead := scanSize - offset
		if toRead > chunkSize {
			toRead = chunkSize
		}
		n, err := ra.ReadAt(buf[:toRead], offset)
		if n > 0 {
			chunk := buf[:n]
			for _, tok := range dangerousPDFTokens {
				if bytes.Contains(chunk, tok) {
					return true
				}
			}
		}
		if err != nil {
			break
		}
		if offset+int64(n) >= scanSize {
			break
		}
		offset += int64(n) - overlap
	}
	return false
}

// ValidateSafeURL allows empty URLs or http/https URLs with a non-empty host.
func ValidateSafeURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: URL harus diawali http:// atau https:// yang valid", ErrValidation)
	}
	return nil
}

func validYouTubeID(id string) bool {
	if len(id) < 6 || len(id) > 20 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validVimeoID(id string) bool {
	if id == "" || len(id) > 15 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// SafeVideoEmbedURL converts YouTube or Vimeo URLs to privacy-preserving embed URLs, returning "" if unrecognized.
// IDs are charset-validated so a crafted URL cannot smuggle path/query
// fragments into the embed src.
func SafeVideoEmbedURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "youtu.be":
		id := strings.Trim(u.Path, "/")
		if validYouTubeID(id) {
			return "https://www.youtube-nocookie.com/embed/" + id
		}
	case "www.youtube.com", "youtube.com", "m.youtube.com":
		if u.Path == "/watch" {
			if vid := u.Query().Get("v"); validYouTubeID(vid) {
				return "https://www.youtube-nocookie.com/embed/" + vid
			}
		}
		if strings.HasPrefix(u.Path, "/embed/") {
			id := strings.TrimPrefix(u.Path, "/embed/")
			if validYouTubeID(id) {
				return "https://www.youtube-nocookie.com/embed/" + id
			}
		}
	case "www.youtube-nocookie.com", "youtube-nocookie.com":
		if strings.HasPrefix(u.Path, "/embed/") {
			id := strings.TrimPrefix(u.Path, "/embed/")
			if validYouTubeID(id) {
				return "https://www.youtube-nocookie.com/embed/" + id
			}
		}
	case "vimeo.com", "www.vimeo.com":
		id := strings.Trim(u.Path, "/")
		if validVimeoID(id) {
			return "https://player.vimeo.com/video/" + id
		}
	case "player.vimeo.com":
		if id := strings.TrimPrefix(u.Path, "/video/"); validVimeoID(id) {
			return "https://player.vimeo.com/video/" + id
		}
	}
	return ""
}

func validateLessonInput(in SaveLessonInput) (SaveLessonInput, error) {
	out := in
	out.Title = strings.TrimSpace(in.Title)
	out.BodyMarkdown = strings.TrimSpace(in.BodyMarkdown)
	out.VideoURL = strings.TrimSpace(in.VideoURL)
	out.ExternalURL = strings.TrimSpace(in.ExternalURL)

	if out.Title == "" {
		return out, fmt.Errorf("%w: judul pelajaran wajib diisi", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("judul pelajaran", out.Title, 200),
		validate.MaxLen("isi pelajaran", out.BodyMarkdown, 100000),
		validate.MaxLen("URL video", out.VideoURL, 2048),
		validate.MaxLen("URL eksternal", out.ExternalURL, 2048),
	} {
		if chk != nil {
			return out, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	switch out.ContentType {
	case "article", "video_embed", "document", "link", "mixed":
	default:
		return out, fmt.Errorf("%w: tipe konten pelajaran tidak valid", ErrValidation)
	}
	if err := ValidateSafeURL(out.VideoURL); err != nil {
		return out, err
	}
	if err := ValidateSafeURL(out.ExternalURL); err != nil {
		return out, err
	}
	if out.SortOrder <= 0 {
		out.SortOrder = 1
	}
	return out, nil
}

// deleteOrLog removes a storage file, logging failures as orphans instead of
// silently swallowing them. The database remains the source of truth, so a
// cleanup failure never fails the already-committed operation.
func deleteOrLog(store *storage.LocalStore, key string) {
	if err := store.Delete(key); err != nil {
		slog.Error("cleanup storage file failed; file orphaned", "storage_key", key, "error", err)
	}
}

// CompletionRecomputer re-evaluates enrollment completion after policy or
// content changes (progress.Service). Optional: nil disables recompute.
type CompletionRecomputer interface {
	RecomputeCourseTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, int, error)
	AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64)
}

// SetCompletionRecomputer wires the progress service after construction
// (avoids an import cycle / construction-order problem in main).
func (s *Service) SetCompletionRecomputer(r CompletionRecomputer) { s.recomputer = r }

func (s *Service) recomputeTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, error) {
	if s.recomputer == nil {
		return nil, nil
	}
	newly, _, err := s.recomputer.RecomputeCourseTx(ctx, tx, courseID, ip)
	return newly, err
}

func (s *Service) afterRecompute(ctx context.Context, newly []int64) {
	if s.recomputer != nil && len(newly) > 0 {
		s.recomputer.AfterCompletionCommit(ctx, newly...)
	}
}

// ensureCanManageTx re-checks course management rights inside the mutation
// transaction (closing the handler check-then-act race with instructor
// removal) for EVERY actor, mirroring course.CanManageCourse: an active
// admin, or an active instructor still assigned to the course. There is
// no trusted-internal-caller bypass: a service mutation with an actorID
// that could not pass the handler check fails here too.
type manageQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func ensureCanManagePool(ctx context.Context, q manageQuerier, actorID, courseID int64) error {
	return ensureCanManage(ctx, q, actorID, courseID)
}

func ensureCanManageTx(ctx context.Context, tx pgx.Tx, actorID, courseID int64) error {
	return ensureCanManage(ctx, tx, actorID, courseID)
}

func ensureCanManage(ctx context.Context, tx manageQuerier, actorID, courseID int64) error {
	var isActive, isAdmin, isInstructor, assigned bool
	err := tx.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT status = 'active' FROM users WHERE id = $1), FALSE),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code IN ('super_admin', 'learning_admin')),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code = 'instructor'),
		  EXISTS (SELECT 1 FROM course_instructors WHERE course_id = $2 AND user_id = $1)
	`, actorID, courseID).Scan(&isActive, &isAdmin, &isInstructor, &assigned)
	if err != nil {
		return fmt.Errorf("recheck course management rights: %w", err)
	}
	if !isActive || (!isAdmin && !(isInstructor && assigned)) {
		return ErrForbiddenManage
	}
	return nil
}
