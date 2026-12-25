package service

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

const (
	// What PostgreSQL uses when it hashes a password itself.
	_scramIterations = 4096
	_scramSaltBytes  = 16
)

// scramVerifier is the form in which PostgreSQL stores a password, see RFC 5803.
// It takes it as is from CREATE ROLE. The password must be ASCII, or it would
// have to be normalised first; those of rig are hexadecimal.
func scramVerifier(password string) (string, error) {
	salt := make([]byte, _scramSaltBytes)
	// Read never fails, see the documentation of crypto/rand.
	_, _ = rand.Read(salt)
	salted, err := pbkdf2.Key(sha256.New, password, salt, _scramIterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("hash a password: %w", err)
	}
	sign := func(text string) []byte {
		mac := hmac.New(sha256.New, salted)
		// A hash never fails to take more.
		_, _ = mac.Write([]byte(text))
		return mac.Sum(nil)
	}
	stored := sha256.Sum256(sign("Client Key"))
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s",
		_scramIterations, encode(salt), encode(stored[:]), encode(sign("Server Key"))), nil
}
