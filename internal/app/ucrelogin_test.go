package app

import (
	"fmt"
	"testing"

	"skylogin/internal/channel"
	"skylogin/internal/ucsdk"
)

func TestUCAutoReloginAndThrottle(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	acc := Account{
		Name:     "uc_test",
		Username: "uc_test",
		Channel:  channel.KeyUC,
		UserID:   "0",
		PlayerID: "uc-acc-1001",
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}
	if err := saveAccountPassword(acc.PlayerID, "13800138000", "secret123"); err != nil {
		t.Fatalf("saveAccountPassword: %v", err)
	}

	origFn := ucReloginFn
	defer func() { ucReloginFn = origFn }()

	calls := 0
	ucReloginFn = func(mobile, password, accountID string) (*ucsdk.Session, error) {
		calls++
		if mobile != "13800138000" || password != "secret123" || accountID != "uc-acc-1001" {
			t.Fatalf("unexpected args: %q %q %q", mobile, password, accountID)
		}
		return &ucsdk.Session{
			SID:          fmt.Sprintf("new-sid-%d", calls),
			RefreshToken: fmt.Sprintf("new-rt-%d", calls),
			AccountID:    accountID,
		}, nil
	}

	list, _ := loadAccounts()
	loaded, ok := findAccount(list, acc.PlayerID)
	if !ok {
		t.Fatal("account not found after save")
	}
	resetReloginThrottle(accountKey(loaded))
	defer resetReloginThrottle(accountKey(loaded))

	if err := ensureUCCredential(&loaded); err != nil {
		t.Fatalf("ensureUCCredential: %v", err)
	}
	if calls != 1 || loaded.GameAuthSign != "new-sid-1" || loaded.RefreshToken != "new-rt-1" || loaded.CredState != "ok" {
		t.Fatalf("unexpected state after relogin: calls=%d acc=%+v", calls, loaded)
	}

	// 冷却窗口内再次触发不应重复打接口
	loaded.GameAuthSign = ""
	if err := ensureUCCredential(&loaded); err == nil {
		t.Fatal("expected cooldown error on immediate second relogin")
	}
	if calls != 1 {
		t.Fatalf("expected calls to stay 1 under cooldown, got %d", calls)
	}

	// 用户手动触发 ReloginAccount 应清掉冷却并成功重登
	if _, err := ReloginAccount(acc.PlayerID); err != nil {
		t.Fatalf("ReloginAccount: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected calls=2 after ReloginAccount, got %d", calls)
	}
	list, _ = loadAccounts()
	after, _ := findAccount(list, acc.PlayerID)
	if after.GameAuthSign != "new-sid-2" || after.RefreshToken != "new-rt-2" {
		t.Fatalf("persisted account mismatch: %+v", after)
	}
}

func TestUCAutoReloginClearsWrongPassword(t *testing.T) {
	root := t.TempDir()
	dataDirFn = func() string { return root }
	defer func() { dataDirFn = defaultDataDir }()

	acc := Account{
		Name:     "uc_bad_pw",
		Username: "uc_bad_pw",
		Channel:  channel.KeyUC,
		UserID:   "0",
		PlayerID: "uc-acc-1002",
	}
	if err := saveAccount(acc); err != nil {
		t.Fatalf("saveAccount: %v", err)
	}
	if err := saveAccountPassword(acc.PlayerID, "13800138000", "wrongpass"); err != nil {
		t.Fatalf("saveAccountPassword: %v", err)
	}

	origFn := ucReloginFn
	defer func() { ucReloginFn = origFn }()
	ucReloginFn = func(mobile, password, accountID string) (*ucsdk.Session, error) {
		return nil, fmt.Errorf("账号或密码错误")
	}

	list, _ := loadAccounts()
	loaded, _ := findAccount(list, acc.PlayerID)
	resetReloginThrottle(accountKey(loaded))
	defer resetReloginThrottle(accountKey(loaded))

	if err := ensureUCCredential(&loaded); err == nil {
		t.Fatal("expected error when password is wrong")
	}

	list, _ = loadAccounts()
	after, _ := findAccount(list, acc.PlayerID)
	if hasSavedPassword(after) {
		t.Fatal("expected wrong saved password to be cleared")
	}
	if after.CredState != "expired" {
		t.Fatalf("expected CredState=expired, got %q", after.CredState)
	}
}
