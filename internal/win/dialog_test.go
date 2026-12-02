package win

import "testing"

func TestIsServerErrorDialogText(t *testing.T) {
	tests := []struct {
		name  string
		texts []string
		want  bool
	}{
		{
			name:  "服务器繁忙提示",
			texts: []string{"提示", "服务器繁忙，请稍后再试"},
			want:  true,
		},
		{
			name:  "服务器错误提示",
			texts: []string{"服务器错误"},
			want:  true,
		},
		{
			name:  "网络异常提示",
			texts: []string{"网络异常"},
			want:  true,
		},
		{
			name:  "连接服务器与超时类提示",
			texts: []string{"无法连接服务器，请检查网络"},
			want:  true,
		},
		{
			name:  "请求超时",
			texts: []string{"请求超时"},
			want:  true,
		},
		{
			name:  "连接超时",
			texts: []string{"连接超时"},
			want:  true,
		},
		{
			name:  "通信失败",
			texts: []string{"与平台通信失败"},
			want:  true,
		},
		{
			name:  "包含退出关键词时拒绝",
			texts: []string{"确认退出"},
			want:  false,
		},
		{
			name:  "同时出现错误词与退出词时拒绝",
			texts: []string{"服务器错误", "是否退出游戏？"},
			want:  false,
		},
		{
			name:  "包含卸载或删除关键词时拒绝",
			texts: []string{"连接服务器失败，是否删除本地缓存"},
			want:  false,
		},
		{
			name:  "包含卸载关键词时拒绝",
			texts: []string{"网络异常，是否卸载组件"},
			want:  false,
		},
		{
			name:  "普通业务文案不匹配",
			texts: []string{"开始游戏", "取消"},
			want:  false,
		},
		{
			name:  "空切片不匹配",
			texts: nil,
			want:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isServerErrorDialogText(tc.texts); got != tc.want {
				t.Fatalf("isServerErrorDialogText(%v) = %v, want %v", tc.texts, got, tc.want)
			}
		})
	}
}

func TestIsConfirmButtonText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "确认", text: "确认", want: true},
		{name: "确定", text: "确定", want: true},
		{name: "重试", text: "重试", want: true},
		{name: "带助记符与空格", text: "  &确定  ", want: true},
		{name: "带OK后缀", text: "确定(OK)", want: true},
		{name: "带助记符后缀", text: "确定(&O)", want: true},
		{name: "确认退出不匹配", text: "确认退出", want: false},
		{name: "开始游戏不匹配", text: "开始游戏", want: false},
		{name: "取消不匹配", text: "取消", want: false},
		{name: "空文本不匹配", text: "", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isConfirmButtonText(tc.text); got != tc.want {
				t.Fatalf("isConfirmButtonText(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}
