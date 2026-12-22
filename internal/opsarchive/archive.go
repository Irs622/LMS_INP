// Package opsarchive implements the encrypted backup archive format used by
// deploy/scripts/backup.sh and restore.sh, plus safe tar extraction.
//
// Format v2 (current): authenticated encryption, streaming.
//
//	magic "INPBAK2\n" | salt(16) | noncePrefix(8) | frames...
//	frame = uint32be(len) | AES-256-GCM ciphertext (len bytes, tag included)
//	key   = PBKDF2-HMAC-SHA256(passphrase, salt, 600000, 32)
//	nonce = noncePrefix || uint32be(frameIndex)
//	AAD   = header || uint32be(frameIndex) || finalFlag(0/1)
//
// The final frame is an empty plaintext frame with finalFlag=1, so a
// truncated archive (missing tail) fails authentication instead of silently
// decrypting a prefix. Any bit flip, reordering, or truncation is detected.
//
// Format v1 (legacy, decrypt-only): openssl enc -aes-256-cbc -pbkdf2
// -iter 200000 -salt ("Salted__" header). Old archives stay restorable, but
// CBC has no authentication, so callers must warn loudly; new backups are
// always written as v2.
package opsarchive

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// MinPassphraseLen is the minimum length for NEW archives. PBKDF2 slows
// guessing but cannot save a short passphrase; legacy archives with shorter
// passphrases stay decryptable (restore must never be blocked by this).
const MinPassphraseLen = 16

// Extraction quotas: a backup archive is trusted only after AEAD +
// checksums, but a corrupt/hostile archive must not fill the disk before
// verification completes. Caps are generous for this LMS (52 MiB uploads)
// and overridable for storage via OPS_MAX_STORAGE_BYTES in cmd/ops.
const (
	MaxArchiveEntryBytes = 8 << 30  // per file inside the outer tar
	MaxArchiveTotalBytes = 16 << 30 // whole outer tar payload
	MaxStorageFiles      = 200000
	MaxStorageFileBytes  = 2 << 30
	MaxStorageTotalBytes = 20 << 30
	QuotaWarnPercent     = 70
	maxMetadataBytes     = 1 << 20
)

const (
	magicV2        = "INPBAK2\n"
	saltLen        = 16
	noncePrefixLen = 8
	headerLen      = len(magicV2) + saltLen + noncePrefixLen
	framePlainLen  = 1 << 20 // 1 MiB plaintext per AEAD frame
	pbkdf2Iter     = 600000
	legacyIter     = 200000
)

// IsV2 reports whether the archive starts with the v2 AEAD magic.
func IsV2(head []byte) bool { return bytes.HasPrefix(head, []byte(magicV2)) }

func deriveKey(passphrase, salt []byte, iter int) []byte {
	key, err := pbkdf2.Key(sha256.New, string(passphrase), salt, iter, 32)
	if err != nil {
		panic(err) // iter/keyLength are constants; cannot fail
	}
	return key
}

// Encrypt streams plaintext from r to w as a v2 AEAD archive.
func Encrypt(w io.Writer, r io.Reader, passphrase []byte) error {
	if len(passphrase) < MinPassphraseLen {
		return fmt.Errorf("passphrase too short for a new archive: %d chars, minimum %d (generate one with: openssl rand -base64 48)", len(passphrase), MinPassphraseLen)
	}
	salt := make([]byte, saltLen)
	noncePrefix := make([]byte, noncePrefixLen)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	if _, err := rand.Read(noncePrefix); err != nil {
		return err
	}
	header := make([]byte, 0, headerLen)
	header = append(header, magicV2...)
	header = append(header, salt...)
	header = append(header, noncePrefix...)
	if _, err := w.Write(header); err != nil {
		return err
	}
	block, err := aes.NewCipher(deriveKey(passphrase, salt, pbkdf2Iter))
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	br := bufio.NewReaderSize(r, framePlainLen)
	buf := make([]byte, framePlainLen)
	var idx uint32
	for {
		n, readErr := io.ReadFull(br, buf)
		final := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		if readErr != nil && !final {
			return readErr
		}
		if err := writeFrame(w, gcm, header, noncePrefix, idx, buf[:n], false); err != nil {
			return err
		}
		idx++
		if final {
			break
		}
	}
	// Authenticated terminator: proves the archive was not truncated.
	return writeFrame(w, gcm, header, noncePrefix, idx, nil, true)
}

func frameAAD(header []byte, idx uint32, final bool) []byte {
	aad := make([]byte, 0, len(header)+5)
	aad = append(aad, header...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], idx)
	aad = append(aad, b[:]...)
	if final {
		aad = append(aad, 1)
	} else {
		aad = append(aad, 0)
	}
	return aad
}

func writeFrame(w io.Writer, gcm cipher.AEAD, header, noncePrefix []byte, idx uint32, plain []byte, final bool) error {
	nonce := make([]byte, 0, 12)
	nonce = append(nonce, noncePrefix...)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], idx)
	nonce = append(nonce, b[:]...)
	ct := gcm.Seal(nil, nonce, plain, frameAAD(header, idx, final))
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(ct)))
	if _, err := w.Write(lb[:]); err != nil {
		return err
	}
	_, err := w.Write(ct)
	return err
}

// Decrypt streams an archive (v2 AEAD, or legacy v1 CBC) to w. It returns
// legacy=true for v1 archives so callers can warn that CBC is unauthenticated
// and integrity rests on the checksums alone.
func Decrypt(w io.Writer, r io.Reader, passphrase []byte) (legacy bool, err error) {
	if len(passphrase) == 0 {
		return false, errors.New("empty passphrase")
	}
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(len(magicV2))
	if err != nil && len(head) == 0 {
		return false, fmt.Errorf("read archive header: %w", err)
	}
	if IsV2(head) {
		return false, decryptV2(w, br, passphrase)
	}
	return true, decryptLegacyCBC(w, br, passphrase)
}

func decryptV2(w io.Writer, br *bufio.Reader, passphrase []byte) error {
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(br, header); err != nil {
		return fmt.Errorf("read v2 header: %w", err)
	}
	salt := header[len(magicV2) : len(magicV2)+saltLen]
	noncePrefix := header[len(magicV2)+saltLen:]
	block, err := aes.NewCipher(deriveKey(passphrase, salt, pbkdf2Iter))
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	var idx uint32
	for {
		var lb [4]byte
		if _, err := io.ReadFull(br, lb[:]); err != nil {
			return fmt.Errorf("archive truncated before authenticated terminator (frame %d): %w", idx, err)
		}
		ctLen := binary.BigEndian.Uint32(lb[:])
		if ctLen > framePlainLen+64 {
			return fmt.Errorf("frame %d length %d exceeds maximum", idx, ctLen)
		}
		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(br, ct); err != nil {
			return fmt.Errorf("archive truncated in frame %d: %w", idx, err)
		}
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, noncePrefix...)
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], idx)
		nonce = append(nonce, b[:]...)
		// Try non-final first, then the terminator form.
		plain, openErr := gcm.Open(nil, nonce, ct, frameAAD(header, idx, false))
		if openErr != nil {
			plain, openErr = gcm.Open(nil, nonce, ct, frameAAD(header, idx, true))
			if openErr != nil {
				return fmt.Errorf("archive authentication failed at frame %d (wrong passphrase or corrupted/tampered archive)", idx)
			}
			if len(plain) != 0 {
				return fmt.Errorf("terminator frame %d is not empty", idx)
			}
			// Nothing may follow the terminator.
			if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
				return errors.New("trailing data after archive terminator")
			}
			return nil
		}
		if _, err := w.Write(plain); err != nil {
			return err
		}
		idx++
	}
}

func decryptLegacyCBC(w io.Writer, br *bufio.Reader, passphrase []byte) error {
	head := make([]byte, 16)
	if _, err := io.ReadFull(br, head); err != nil {
		return fmt.Errorf("read legacy header: %w", err)
	}
	if string(head[:8]) != "Salted__" {
		return errors.New("unrecognized archive format (neither INPBAK2 AEAD nor legacy openssl Salted__)")
	}
	salt := head[8:16]
	// openssl enc -pbkdf2 derives key+IV (32+16 bytes) in one PBKDF2 run.
	derived, err := pbkdf2.Key(sha256.New, string(passphrase), salt, legacyIter, 48)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return err
	}
	mode := cipher.NewCBCDecrypter(block, derived[32:48])
	buf := make([]byte, 64<<10)
	var carry []byte
	for {
		n, readErr := br.Read(buf)
		eof := errors.Is(readErr, io.EOF)
		if n > 0 || eof {
			data := append(carry, buf[:n]...)
			// Keep the last block back for PKCS#7 unpadding until EOF.
			usable := len(data)
			if !eof {
				usable = len(data) - aes.BlockSize
				if usable < 0 {
					usable = 0
				}
			}
			usable -= usable % aes.BlockSize
			if usable > 0 {
				plain := make([]byte, usable)
				mode.CryptBlocks(plain, data[:usable])
				if eof {
					plain, err = pkcs7Unpad(plain)
					if err != nil {
						return err
					}
				}
				if _, err := w.Write(plain); err != nil {
					return err
				}
			}
			carry = append([]byte(nil), data[usable:]...)
		}
		if eof {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if len(carry) != 0 {
		return errors.New("legacy archive length is not a multiple of the AES block size")
	}
	return nil
}

func pkcs7Unpad(b []byte) ([]byte, error) {
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
	}
	pad := int(b[len(b)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(b) {
		return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
	}
	for _, c := range b[len(b)-pad:] {
		if int(c) != pad {
			return nil, errors.New("legacy archive has invalid padding (wrong passphrase?)")
		}
	}
	return b[:len(b)-pad], nil
}

// --- Safe tar handling -------------------------------------------------------
