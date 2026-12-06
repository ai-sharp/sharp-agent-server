package authtoken

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
)

const (
	passwordIterations = 600000
	MinPasswordLength  = 6
	MaxPasswordLength  = 1024
)

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)

func ValidUsername(name string) bool { return usernamePattern.MatchString(name) }

func ValidEmail(email string) bool {
	if len(email) > 254 {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email && strings.Contains(email, "@")
}

func NewPassword(password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	return passwordHash(password, salt)
}

func passwordHash(password string, salt []byte) (string, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, 32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(key), nil
}

func CheckPassword(hash, password string) bool {
	part, _, ok := strings.Cut(hash, ":")
	salt, err := hex.DecodeString(part)
	if !ok || err != nil || len(salt) != 16 {
		return false
	}
	expected, err := passwordHash(password, salt)
	return err == nil && subtle.ConstantTimeCompare([]byte(hash), []byte(expected)) == 1
}

func NewToken() (string, []byte) {
	token := make([]byte, 32)
	rand.Read(token)
	digest := sha256.Sum256(token)
	return base64.RawURLEncoding.EncodeToString(token), digest[:]
}

func Bearer(r *http.Request) []byte {
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(value) != 43 {
		return nil
	}
	token, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(token) != 32 {
		return nil
	}
	digest := sha256.Sum256(token)
	return digest[:]
}
