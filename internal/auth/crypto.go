package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

func validPassword(p string) bool { return len(p) >= 12 && len(p) <= 1024 }

func HashPassword(password string) (string, error) {
	if !validPassword(password) {
		return "", errors.New("password must contain 12 to 1024 bytes")
	}
	var salt [16]byte
	rand.Read(salt[:])
	var rounds, memory uint32 = 2, 19456
	if testing.Testing() {
		rounds, memory = 1, 64
	}
	key := argon2.IDKey([]byte(password), salt[:], rounds, memory, 1, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=1$", memory, rounds) + base64.RawStdEncoding.EncodeToString(salt[:]) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}

func verifyPassword(encoded, password string) bool {
	if len(encoded) > 512 {
		return false
	}
	fields := strings.Split(encoded, "$")
	if len(fields) != 6 || fields[0] != "" || fields[1] != "argon2id" || fields[2] != "v=19" {
		return false
	}
	var memory, rounds uint32
	var threads uint8
	if _, err := fmt.Sscanf(fields[3], "m=%d,t=%d,p=%d", &memory, &rounds, &threads); err != nil || threads == 0 || threads > 16 || rounds == 0 || rounds > 16 || memory < 8*uint32(threads) || memory > 262144 || fields[3] != fmt.Sprintf("m=%d,t=%d,p=%d", memory, rounds, threads) {
		return false
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(fields[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false
	}
	hash, err := base64.RawStdEncoding.Strict().DecodeString(fields[5])
	if err != nil || len(hash) < 16 || len(hash) > 64 {
		return false
	}
	key := argon2.IDKey([]byte(password), salt, rounds, memory, threads, uint32(len(hash)))
	return subtle.ConstantTimeCompare(key, hash) == 1
}

type claims struct {
	jwt.RegisteredClaims
	SessionID   string `json:"sid"`
	Role        string `json:"role"`
	AuthVersion int64  `json:"auth_version"`
	Purpose     string `json:"session_purpose"`
}

func loadKey(cfg Config) (ed25519.PrivateKey, error) {
	private, err := os.ReadFile(cfg.SigningKeyPath)
	if err != nil {
		return nil, err
	}
	defer clear(private)
	signer, err := jwt.ParseEdPrivateKeyFromPEM(private)
	if err != nil {
		return nil, err
	}
	key, ok := signer.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("expected Ed25519 private key")
	}
	public, err := os.ReadFile(cfg.VerificationKeyPath)
	if err != nil {
		return nil, err
	}
	verifier, err := jwt.ParseEdPublicKeyFromPEM(public)
	if err != nil {
		return nil, err
	}
	if !key.Public().(ed25519.PublicKey).Equal(verifier) {
		return nil, errors.New("console signing and verification keys do not match")
	}
	return key, nil
}

func (s *Service) parseToken(raw string) (claims, error) {
	var c claims
	_, err := jwt.ParseWithClaims(raw, &c, func(t *jwt.Token) (any, error) {
		if t.Header["kid"] != s.cfg.KeyID {
			return nil, errUnauthorized
		}
		return s.key.Public(), nil
	}, jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithIssuer(s.cfg.Issuer), jwt.WithAudience(s.cfg.Audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(5*time.Second))
	if err != nil || c.IssuedAt == nil || uuid.Validate(c.Subject) != nil || uuid.Validate(c.SessionID) != nil || uuid.Validate(c.ID) != nil || c.AuthVersion < 1 {
		return claims{}, errUnauthorized
	}
	if c.Purpose == "" {
		c.Purpose = "normal"
	}
	return c, nil
}

type issued struct {
	Token         string `json:"access_token"`
	TokenType     string `json:"token_type"`
	ExpiresIn     int64  `json:"expires_in"`
	User          user   `json:"user"`
	refresh       string
	refreshExpiry time.Time
}

func (i issued) hash() []byte { h := sha256.Sum256([]byte(i.refresh)); return h[:] }

func (s *Service) issue(u user, sid string) (issued, error) {
	now := time.Now().UTC()
	access := now.Add(time.Duration(s.cfg.AccessTokenTTLSeconds) * time.Second)
	refresh := now.Add(time.Duration(s.cfg.RefreshTokenTTLSeconds) * time.Second)
	if u.ChangeRequired {
		if u.TemporaryExpiry == nil || u.TemporaryExpiry.Unix() <= now.Unix() {
			return issued{}, errUnauthorized
		}
		if u.TemporaryExpiry.Before(access) {
			access = *u.TemporaryExpiry
		}
		if u.TemporaryExpiry.Before(refresh) {
			refresh = *u.TemporaryExpiry
		}
	}
	c := claims{RegisteredClaims: jwt.RegisteredClaims{Subject: u.ID, Issuer: s.cfg.Issuer, ID: uuid.NewString(), IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(access)}, SessionID: sid, Role: u.Role, AuthVersion: u.version, Purpose: u.purpose()}
	// Rust's AccessClaims expects aud to be a string rather than an array.
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, struct {
		claims
		Audience string `json:"aud"`
	}{c, s.cfg.Audience})
	token.Header["kid"] = s.cfg.KeyID
	signed, err := token.SignedString(s.key)
	if err != nil {
		return issued{}, err
	}
	var secret [32]byte
	rand.Read(secret[:])
	return issued{Token: signed, TokenType: "Bearer", ExpiresIn: access.Unix() - now.Unix(), User: u, refresh: sid + "." + hex.EncodeToString(secret[:]), refreshExpiry: refresh}, nil
}
func VerifyPassword(encoded, password string) bool { return verifyPassword(encoded, password) }
