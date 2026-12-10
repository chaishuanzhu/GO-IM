// Package console 提供多应用管理后台 REST API（/console/v1/*）：
// 平台超级管理员与开发者双角色认证、应用管理、包名白名单、API Key、应用内 IM 终端用户管控与安全审计。
package console

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/im/internal/appauth"
	"golang.org/x/crypto/bcrypt"
)

// Prefix 是管理后台 API 的路由前缀。
const Prefix = "/console/v1/"

type consoleClaims struct {
	UserID int64  `json:"cid"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Ver    int64  `json:"ver"`
	jwtlib.RegisteredClaims
}

func (a *API) signToken(u *appauth.ConsoleUser) (string, error) {
	claims := consoleClaims{
		UserID: u.ID,
		Email:  u.Email,
		Role:   u.Role,
		Ver:    u.TokenVersion,
		RegisteredClaims: jwtlib.RegisteredClaims{
			Issuer:    "goim-console",
			IssuedAt:  jwtlib.NewNumericDate(time.Now()),
			ExpiresAt: jwtlib.NewNumericDate(time.Now().Add(24 * time.Hour)),
		},
	}
	tok := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, claims)
	return tok.SignedString(a.jwtSecret)
}

func (a *API) parseToken(tokenStr string) (*consoleClaims, error) {
	tok, err := jwtlib.ParseWithClaims(tokenStr, &consoleClaims{}, func(t *jwtlib.Token) (any, error) {
		if _, ok := t.Method.(*jwtlib.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return a.jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	c, ok := tok.Claims.(*consoleClaims)
	if !ok || !tok.Valid {
		return nil, errors.New("invalid token")
	}
	return c, nil
}

// authenticate 从 Authorization: Bearer <token> 校验后台账号状态与 token_version。
func (a *API) authenticate(r *http.Request) (*appauth.ConsoleUser, int, error) {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authz, "Bearer ") {
		return nil, http.StatusUnauthorized, errors.New("missing bearer token")
	}
	claims, err := a.parseToken(strings.TrimSpace(strings.TrimPrefix(authz, "Bearer ")))
	if err != nil {
		return nil, http.StatusUnauthorized, errors.New("invalid or expired token")
	}
	u, err := a.store.GetConsoleUserByID(r.Context(), claims.UserID)
	if err != nil {
		return nil, http.StatusUnauthorized, errors.New("console user not found")
	}
	if u.Status != 1 {
		return nil, http.StatusForbidden, errors.New("account disabled")
	}
	if u.TokenVersion != claims.Ver {
		return nil, http.StatusUnauthorized, errors.New("token revoked")
	}
	return u, 0, nil
}

// authorizeApp 校验当前登录用户是否有权操作 appID（超管放行全部，开发者仅限本人名下应用）。
func (a *API) authorizeApp(ctx context.Context, actor *appauth.ConsoleUser, appID string) (*appauth.App, int, error) {
	app, err := a.store.GetApp(ctx, appID)
	if err != nil {
		if errors.Is(err, appauth.ErrNotFound) {
			return nil, http.StatusNotFound, errors.New("app not found")
		}
		return nil, http.StatusInternalServerError, err
	}
	if actor.Role != appauth.RoleSuperAdmin && app.OwnerID != actor.ID {
		return nil, http.StatusForbidden, errors.New("forbidden: not app owner")
	}
	return app, 0, nil
}

func hashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func checkPasswordHash(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

func generateInitialPassword() string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
