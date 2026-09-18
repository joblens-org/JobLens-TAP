// scrypt 密码哈希：格式 scrypt$N$r$p$salt_b64$hash_b64（base64 标准编码），
// 与 legacy backend/auth/passwd.py 的 hash_password/verify_password 双向互认。
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

// scrypt 参数对照 Python _SCRYPT_N/_SCRYPT_R/_SCRYPT_P/_DKLEN；
// scryptMaxMemory 为畸形大参数的内存上限（Python 端由 OpenSSL maxmem
// 兜底抛 ValueError → verify 返回 False，Go 端以同等方向拒绝）。
const (
	scryptN      = 1 << 14
	scryptR      = 8
	scryptP      = 1
	scryptDKLen  = 32
	saltLen      = 16
	scryptMaxMem = 64 << 20
)

// HashPassword 对照 Python hash_password：随机 16 字节 salt。
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read salt: %w", err)
	}
	dk, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptDKLen)
	if err != nil {
		return "", fmt.Errorf("scrypt: %w", err)
	}
	return "scrypt$" + strings.Join([]string{
		strconv.Itoa(scryptN), strconv.Itoa(scryptR), strconv.Itoa(scryptP),
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(dk),
	}, "$"), nil
}

// VerifyPassword 对照 Python verify_password：解析失败一律 (false, nil) 不报错
// （except ValueError/TypeError → False）；dklen 取自存储哈希长度；常量时间比较。
func VerifyPassword(password, stored string) (bool, error) {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false, nil
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		return false, nil
	}
	r, err := strconv.Atoi(parts[2])
	if err != nil {
		return false, nil
	}
	p, err := strconv.Atoi(parts[3])
	if err != nil {
		return false, nil
	}
	salt, err := base64.StdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false, nil
	}
	expected, err := base64.StdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) == 0 {
		return false, nil
	}
	// 防畸形大参数 DoS：128*N*r*p 超限直接拒绝（合法向量 16384/8/1 远低于上限）
	if n <= 0 || r <= 0 || p <= 0 || 128*n*r*p > scryptMaxMem || n > (1<<31) {
		return false, nil
	}
	dk, err := scrypt.Key([]byte(password), salt, n, r, p, len(expected))
	if err != nil {
		return false, nil
	}
	return subtle.ConstantTimeCompare(dk, expected) == 1, nil
}
