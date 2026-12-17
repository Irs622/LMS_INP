package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemoryKiB uint32 = 64 * 1024 // 64 MiB per verification
	argonTime      uint32 = 2
	argonThreads   uint8  = 2
	argonSaltLen          = 16
	argonKeyLen    uint32 = 32
	maxConcurrent         = 4 // bounds memory usage (~256 MiB max) on a 4 GB VPS
)

// ErrInvalidPasswordHash indicates a malformed stored PHC password hash.
var ErrInvalidPasswordHash = errors.New("invalid argon2id hash format")

var hashSemaphore = make(chan struct{}, maxConcurrent)

func acquireSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("acquire password hash slot: %w", err)
	}
	select {
	case hashSemaphore <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("acquire password hash slot: %w", ctx.Err())
	}
}

func releaseSlot() {
	<-hashSemaphore
}

// HashPassword hashes a plaintext password with Argon2id using a bounded concurrency semaphore.
func HashPassword(ctx context.Context, password string) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	if err := acquireSlot(ctx); err != nil {
		return "", err
	}
	defer releaseSlot()

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)

	encoded := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonTime, argonThreads, b64Salt, b64Hash)
	return encoded, nil
}

// VerifyPassword checks a plaintext password against a stored Argon2id PHC hash in constant time.
func VerifyPassword(ctx context.Context, password, encodedHash string) (bool, error) {
	if password == "" || encodedHash == "" {
		return false, nil
	}

	mem, timeCost, threads, salt, expectedHash, err := decodeArgon2idHash(encodedHash)
	if err != nil {
		return false, err
	}

	if err := acquireSlot(ctx); err != nil {
		return false, err
	}
	defer releaseSlot()

	actualHash := argon2.IDKey([]byte(password), salt, timeCost, mem, threads, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(actualHash, expectedHash) == 1, nil
}

func decodeArgon2idHash(encoded string) (memory, timeCost uint32, threads uint8, salt, hash []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
	}

	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
	}

	var memVal, timeVal, threadVal uint64
	for _, kv := range strings.Split(parts[3], ",") {
		pair := strings.SplitN(kv, "=", 2)
		if len(pair) != 2 {
			return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
		}
		v, parseErr := strconv.ParseUint(pair[1], 10, 32)
		if parseErr != nil {
			return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
		}
		switch pair[0] {
		case "m":
			memVal = v
		case "t":
			timeVal = v
		case "p":
			threadVal = v
		default:
			return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
		}
	}
	if memVal == 0 || timeVal == 0 || threadVal == 0 || threadVal > 255 {
		return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
	}

	salt, err = base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
	}

	hash, err = base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(hash) == 0 {
		return 0, 0, 0, nil, nil, ErrInvalidPasswordHash
	}

	return uint32(memVal), uint32(timeVal), uint8(threadVal), salt, hash, nil
}
