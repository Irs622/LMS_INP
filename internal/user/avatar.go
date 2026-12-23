package user

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"inpartner-lms/internal/imaging"
	"inpartner-lms/internal/storage"

	"github.com/jackc/pgx/v5"
)

const (
	MaxAvatarBytes     = 2 << 20 // 2 MiB
	maxAvatarDimension = 4096
	maxAvatarPixels    = 16_000_000
	avatarTargetSize   = 256
	avatarJPEGQuality  = 85
)

// SetStore attaches a LocalStore used for profile avatar uploads.
func (s *Service) SetStore(store *storage.LocalStore) {
	s.store = store
}

// encodeAvatarJPEG validates raw JPEG/PNG bytes, rejects overly large images,
// center-crops to a square, resizes to 256x256, and re-encodes as JPEG (which
// strips EXIF/GPS metadata).
func encodeAvatarJPEG(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: file foto profil kosong", ErrValidation)
	}
	if len(raw) > MaxAvatarBytes {
		return nil, fmt.Errorf("%w: ukuran foto profil maksimal 2 MB", ErrValidation)
	}

	mime := http.DetectContentType(raw)
	if mime != "image/jpeg" && mime != "image/png" {
		return nil, fmt.Errorf("%w: format foto profil harus JPG atau PNG", ErrValidation)
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: file gambar tidak dapat dibaca", ErrValidation)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxAvatarDimension || cfg.Height > maxAvatarDimension || int64(cfg.Width)*int64(cfg.Height) > maxAvatarPixels {
		return nil, fmt.Errorf("%w: dimensi foto profil terlalu besar", ErrValidation)
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: file gambar rusak atau tidak didukung", ErrValidation)
	}

	// Re-encoding drops EXIF, so bake the orientation into the pixels first.
	src = imaging.ApplyOrientation(src, imaging.JPEGOrientation(raw))

	bounds := src.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	side := w
	if h < side {
		side = h
	}
	cropX := bounds.Min.X + (w-side)/2
	cropY := bounds.Min.Y + (h-side)/2

	dst := image.NewRGBA(image.Rect(0, 0, avatarTargetSize, avatarTargetSize))
	// Fill white first so transparent PNGs do not render with black backgrounds in JPEG.
	for y := 0; y < avatarTargetSize; y++ {
		for x := 0; x < avatarTargetSize; x++ {
			dst.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}

	scale := float64(side) / float64(avatarTargetSize)
	for y := 0; y < avatarTargetSize; y++ {
		sy := float64(cropY) + (float64(y)+0.5)*scale - 0.5
		sy0 := int(sy)
		if sy0 < cropY {
			sy0 = cropY
		}
		sy1 := sy0 + 1
		if sy1 >= cropY+side {
			sy1 = cropY + side - 1
		}
		fy := sy - float64(sy0)
		if fy < 0 {
			fy = 0
		}

		for x := 0; x < avatarTargetSize; x++ {
			sx := float64(cropX) + (float64(x)+0.5)*scale - 0.5
			sx0 := int(sx)
			if sx0 < cropX {
				sx0 = cropX
			}
			sx1 := sx0 + 1
			if sx1 >= cropX+side {
				sx1 = cropX + side - 1
			}
			fx := sx - float64(sx0)
			if fx < 0 {
				fx = 0
			}

			r00, g00, b00, a00 := src.At(sx0, sy0).RGBA()
			r10, g10, b10, a10 := src.At(sx1, sy0).RGBA()
			r01, g01, b01, a01 := src.At(sx0, sy1).RGBA()
			r11, g11, b11, a11 := src.At(sx1, sy1).RGBA()

			blend := func(c00, c10, c01, c11 uint32) float64 {
				top := float64(c00)*(1-fx) + float64(c10)*fx
				bot := float64(c01)*(1-fx) + float64(c11)*fx
				return (top*(1-fy) + bot*fy) / 65535.0
			}
			a := blend(a00, a10, a01, a11)
			r := blend(r00, r10, r01, r11) + (1 - a)
			g := blend(g00, g10, g01, g11) + (1 - a)
			b := blend(b00, b10, b01, b11) + (1 - a)

			clampByte := func(v float64) uint8 {
				if v <= 0 {
					return 0
				}
				if v >= 1 {
					return 255
				}
				return uint8(v*255 + 0.5)
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: clampByte(r),
				G: clampByte(g),
				B: clampByte(b),
				A: 255,
			})
		}
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: avatarJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode avatar jpeg: %w", err)
	}
	return out.Bytes(), nil
}

// UpdateOwnAvatar validates, stores, and links a new avatar for userID.
func (s *Service) UpdateOwnAvatar(ctx context.Context, userID int64, raw []byte) error {
	if s.store == nil {
		return errors.New("penyimpanan foto profil belum dikonfigurasi")
	}
	jpegData, err := encodeAvatarJPEG(raw)
	if err != nil {
		return err
	}

	newKey, _, err := s.store.Save(storage.BucketAvatars, ".jpg", bytes.NewReader(jpegData))
	if err != nil {
		return fmt.Errorf("save avatar file: %w", err)
	}

	var oldKey string
	err = s.pool.QueryRow(ctx, `SELECT COALESCE(avatar_storage_key, '') FROM users WHERE id = $1`, userID).Scan(&oldKey)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.store.Delete(newKey)
		return ErrUserNotFound
	}
	if err != nil {
		_ = s.store.Delete(newKey)
		return fmt.Errorf("load previous avatar key: %w", err)
	}

	if _, err := s.pool.Exec(ctx, `UPDATE users SET avatar_storage_key = $1, updated_at = NOW() WHERE id = $2`, newKey, userID); err != nil {
		_ = s.store.Delete(newKey)
		return fmt.Errorf("update avatar key: %w", err)
	}

	if oldKey != "" && oldKey != newKey {
		if rmErr := s.store.Delete(oldKey); rmErr != nil {
			slog.Warn("delete old avatar failed", "user_id", userID, "error", rmErr)
		}
	}
	return nil
}

// RemoveOwnAvatar clears the user's avatar key and removes the stored file.
func (s *Service) RemoveOwnAvatar(ctx context.Context, userID int64) error {
	var oldKey string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(avatar_storage_key, '') FROM users WHERE id = $1`, userID).Scan(&oldKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("load avatar key: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE users SET avatar_storage_key = '', updated_at = NOW() WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("clear avatar key: %w", err)
	}
	if s.store != nil && oldKey != "" {
		if rmErr := s.store.Delete(oldKey); rmErr != nil {
			slog.Warn("delete removed avatar failed", "user_id", userID, "error", rmErr)
		}
	}
	return nil
}

// OpenAvatar returns an open file handle and storage key for userID's avatar.
func (s *Service) OpenAvatar(ctx context.Context, userID int64) (io.ReadCloser, string, error) {
	if s.store == nil {
		return nil, "", ErrUserNotFound
	}
	var key string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(avatar_storage_key, '') FROM users WHERE id = $1`, userID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) || strings.TrimSpace(key) == "" {
		return nil, "", ErrUserNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("query avatar key: %w", err)
	}
	f, err := s.store.Open(key)
	if err != nil {
		return nil, "", err
	}
	return f, key, nil
}
