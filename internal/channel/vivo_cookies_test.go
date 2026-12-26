package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVivoCookieRefreshOpenToken_CapturesSetCookieAndHandlesFormats(t *testing.T) {
	oldBase := vivoJointWebBase
	defer func() { vivoJointWebBase = oldBase }()

	mode := "string"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("vivo_account_cookie_iqoo_vivotoken")
		if err != nil || ck.Value == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":401,"msg":"not login"}`))
			return
		}
		if r.URL.Path == "/h5/union/get" {
			http.SetCookie(w, &http.Cookie{
				Name:     "vivo_account_cookie_iqoo_checksum",
				Value:    "new-chk",
				Domain:   ".vivo.com.cn",
				Path:     "/",
				HttpOnly: true,
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"openId":"master-1","subAccounts":[{"subOpenId":"sub-1","nickName":"默认账号"}]}}`))
			return
		}
		if r.URL.Path == "/h5/union/use" {
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm: %v", err)
			}
			if r.Form.Get("subOpenId") != "sub-1" || r.Form.Get("gamePackage") != VivoGamePackage {
				t.Fatalf("unexpected form: %v", r.Form)
			}
			http.SetCookie(w, &http.Cookie{
				Name:   "vivo_account_cookie_iqoo_vivotoken",
				Value:  "rotated-vt",
				Domain: ".vivo.com.cn",
				Path:   "/",
			})
			w.Header().Set("Content-Type", "application/json")
			if mode == "string" {
				_, _ = w.Write([]byte(`{"code":0,"data":"_STV_NEW_STRING"}`))
			} else {
				_, _ = w.Write([]byte(`{"code":0,"data":{"openToken":"_STV_NEW_OBJ"}}`))
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	vivoJointWebBase = srv.URL

	// 1. 扁平 cookies 输入 + data 为字符串
	store1 := &VivoCookieStore{
		Cookies: map[string]string{
			"vivo_account_cookie_iqoo_vivotoken": "init-vt",
		},
	}
	tok, updated, changed, err := VivoCookieRefreshOpenToken(context.Background(), store1, "sub-1")
	if err != nil {
		t.Fatalf("VivoCookieRefreshOpenToken string mode: %v", err)
	}
	if tok != "_STV_NEW_STRING" {
		t.Fatalf("unexpected token: %q", tok)
	}
	if !changed || updated == nil || updated.Cookies["vivo_account_cookie_iqoo_vivotoken"] != "rotated-vt" ||
		updated.Cookies["vivo_account_cookie_iqoo_checksum"] != "new-chk" {
		t.Fatalf("expected updated cookies captured, got changed=%v updated=%+v", changed, updated)
	}

	// 2. cookieRecords 输入 + data 为对象
	mode = "object"
	tok2, _, _, err := VivoCookieRefreshOpenToken(context.Background(), updated, "sub-1")
	if err != nil {
		t.Fatalf("VivoCookieRefreshOpenToken object mode: %v", err)
	}
	if tok2 != "_STV_NEW_OBJ" {
		t.Fatalf("unexpected token2: %q", tok2)
	}

	// 3. 序列化与反序列化回环
	raw, err := MarshalVivoCookieStore(updated)
	if err != nil {
		t.Fatalf("MarshalVivoCookieStore: %v", err)
	}
	parsed, err := ParseVivoCookieStore(raw)
	if err != nil || !parsed.HasValidCookies() {
		t.Fatalf("ParseVivoCookieStore: err=%v parsed=%+v", err, parsed)
	}
}

func TestVivoCookieCheck_Expired(t *testing.T) {
	oldBase := vivoJointWebBase
	defer func() { vivoJointWebBase = oldBase }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": -1, "msg": "not login"})
	}))
	defer srv.Close()
	vivoJointWebBase = srv.URL

	store := &VivoCookieStore{
		Cookies: map[string]string{"vivo_account_cookie_iqoo_vivotoken": "bad"},
	}
	_, _, err := VivoCookieCheck(context.Background(), store)
	if !errors.Is(err, ErrVivoCookieExpired) {
		t.Fatalf("expected ErrVivoCookieExpired, got %v", err)
	}
}

func TestVivoCookieTransient5xxAndHTMLAndRedirect(t *testing.T) {
	oldBase := vivoJointWebBase
	defer func() { vivoJointWebBase = oldBase }()

	mode := "502"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "502":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gateway"))
		case "html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>系统繁忙</html>"))
		case "302":
			http.Redirect(w, r, "https://passport.vivo.com.cn/#/login", http.StatusFound)
		}
	}))
	defer srv.Close()
	vivoJointWebBase = srv.URL

	store := &VivoCookieStore{
		Cookies: map[string]string{"vivo_account_cookie_iqoo_vivotoken": "tok"},
	}

	_, _, err := VivoCookieCheck(context.Background(), store)
	if !errors.Is(err, ErrVivoCookieTemporary) || errors.Is(err, ErrVivoCookieExpired) {
		t.Fatalf("502 should return ErrVivoCookieTemporary, got %v", err)
	}

	mode = "html"
	_, _, err = VivoCookieCheck(context.Background(), store)
	if !errors.Is(err, ErrVivoCookieTemporary) || errors.Is(err, ErrVivoCookieExpired) {
		t.Fatalf("HTML busy page should return ErrVivoCookieTemporary, got %v", err)
	}

	mode = "302"
	_, _, err = VivoCookieCheck(context.Background(), store)
	if !errors.Is(err, ErrVivoCookieExpired) {
		t.Fatalf("302 redirect should return ErrVivoCookieExpired, got %v", err)
	}
}
