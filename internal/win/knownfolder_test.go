//go:build windows

package win

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPicturesDir(t *testing.T) {
	dir, err := PicturesDir()
	if err != nil {
		t.Fatalf("PicturesDir 失败: %v", err)
	}
	if dir == "" || !filepath.IsAbs(dir) {
		t.Fatalf("PicturesDir 返回无效路径: %q", dir)
	}
}

func TestCreateAndRemoveDirLink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target_pictures", "账号1")
	link := filepath.Join(root, "mirror", "data", "images")

	// 先放一个空目录模拟镜像已建好的 images 目录
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := CreateDirLink(link, target); err != nil {
		t.Fatalf("CreateDirLink 失败: %v", err)
	}
	if !IsReparseDir(link) {
		t.Fatalf("预期 %s 是目录重解析点", link)
	}

	// 通过链接写入文件，应实时落到 target 目录
	sampleName := "Screenshot_20261224_210000.jpg"
	wantData := []byte("fake-jpeg-data")
	if err := os.WriteFile(filepath.Join(link, sampleName), wantData, 0o644); err != nil {
		t.Fatalf("通过链接写文件失败: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(target, sampleName))
	if err != nil {
		t.Fatalf("目标目录未看到新文件: %v", err)
	}
	if string(got) != string(wantData) {
		t.Fatalf("文件内容不匹配: got %q, want %q", got, wantData)
	}

	// 断开链接后，目标目录与里面的文件必须完好无损
	if err := RemoveDirLink(link); err != nil {
		t.Fatalf("RemoveDirLink 失败: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("链接目录应已删除，实际 err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(target, sampleName)); err != nil {
		t.Fatalf("目标照片被误删: %v", err)
	}
}

func TestCreateDirLinkRefusesNonEmptyDir(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	link := filepath.Join(root, "existing_images")
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(link, "keep.jpg"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CreateDirLink(link, target); err == nil {
		t.Fatalf("非空目录应当拒绝覆盖建链")
	}
	if _, err := os.Stat(filepath.Join(link, "keep.jpg")); err != nil {
		t.Fatalf("原有文件被破坏: %v", err)
	}
}
