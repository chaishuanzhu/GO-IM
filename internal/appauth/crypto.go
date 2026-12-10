package appauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// SecretBox 使用 AES-256-GCM 加密 API Key / Webhook Secret 以便安全落库。
type SecretBox struct {
	key [32]byte
}

// NewSecretBox 从任意字符串主密钥派生 32 字节 AES-256 密钥。
func NewSecretBox(masterKey string) *SecretBox {
	if masterKey == "" {
		masterKey = "goim-default-dev-master-key-change-in-production"
	}
	return &SecretBox{key: sha256.Sum256([]byte(masterKey))}
}

// Encrypt 返回 nonce||ciphertext。
func (b *SecretBox) Encrypt(plaintext string) ([]byte, error) {
	if plaintext == "" {
		return nil, nil
	}
	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

// Decrypt 解密 Encrypt 生成的密文。
func (b *SecretBox) Decrypt(ciphertext []byte) (string, error) {
	if len(ciphertext) == 0 {
		return "", nil
	}
	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(ciphertext) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// HashSecret 返回 SHA-256 十六进制摘要。
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// EqualHash 常量时间比对明文与 SHA-256 hex 摘要。
func EqualHash(secret, expectedHex string) bool {
	if secret == "" || expectedHex == "" {
		return false
	}
	got := HashSecret(secret)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedHex)) == 1
}

// GenerateAppID 根据应用名生成人类可读且带随机后缀的唯一 AppID。
func GenerateAppID(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() >= 12 {
				break
			}
		} else if (r == ' ' || r == '-' || r == '_') && b.Len() > 0 && b.String()[b.Len()-1] != '_' {
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "_")
	if slug == "" {
		slug = "app"
	}
	return fmt.Sprintf("app_%s_%s", slug, randomHex(4))
}

// GenerateAPIKeyPair 生成新的 key_id 与明文 secret。
func GenerateAPIKeyPair() (keyID, secret string) {
	return "gk_live_" + randomHex(6), "gsec_" + randomHex(20)
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf)
}
