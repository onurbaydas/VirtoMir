package virt

import (
	"crypto/rand"
	"errors"
)

// HashForRequests is a $6$ hash for servers that check a password with every request, as nginx
// does: the format's default of 5000 rounds takes them milliseconds, where the
// hash for sign-ins (HashPassword) would take each request half a second.
func HashForRequests(password string) (string, error) {
	if password == "" {
		return "", errors.New("the password is empty")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	for i := range salt {
		salt[i] = cryptAlphabet[int(salt[i])%len(cryptAlphabet)]
	}
	return sha512Crypt([]byte(password), salt, 5000), nil
}
