package outdir

import (
	"strings"
	"testing"
)

func fakeEnv(m map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := m[strings.ToUpper(name)]
		return v, ok
	}
}

var testEnv = fakeEnv(map[string]string{
	"USERPROFILE": `C:\Users\诺克斯`,
	"DESKTOP":     `C:\Users\诺克斯\Desktop`,
})

func norm(t *testing.T, raw string) (string, error) {
	t.Helper()
	return Normalize(raw, `D:\work\app`, `C:\Users\诺克斯`, testEnv)
}

func TestClean(t *testing.T) {
	cases := map[string]string{
		`  D:\音乐  `:        `D:\音乐`,
		`"D:\音乐"`:          `D:\音乐`,
		`  "D:\My Music" `: `D:\My Music`,
		"D:\\音乐\r\n":       `D:\音乐`,
		`""D:\音乐""`:        `D:\音乐`,
	}
	for in, want := range cases {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeOK(t *testing.T) {
	cases := map[string]string{
		`D:\音乐`:                   `D:\音乐`,
		`"D:\音乐"`:                 `D:\音乐`,
		`  d:\音乐\新建 文件夹\  `:       `D:\音乐\新建 文件夹`,
		`D:/音乐/子目录`:               `D:\音乐\子目录`,
		`%USERPROFILE%\Desktop`:   `C:\Users\诺克斯\Desktop`,
		`%userprofile%\Downloads`: `C:\Users\诺克斯\Downloads`,
		`~\Music`:                 `C:\Users\诺克斯\Music`,
		`~`:                       `C:\Users\诺克斯`,
		`out`:                     `D:\work\app\out`,
		`.\out`:                   `D:\work\app\out`,
		`..\out`:                  `D:\work\out`,
		`..\..\out`:               `D:\out`,
		`\音乐`:                     `D:\音乐`,
		`D:音乐`:                    `D:\音乐`,
		`D:\`:                     `D:\`,
		`\\NAS\music\下载`:          `\\NAS\music\下载`,
		`\\NAS\music`:             `\\NAS\music`,
		`D:\音乐.`:                  `D:\音乐`,
		`D:\音乐 `:                  `D:\音乐`,
		`D:\\\\音乐\\\\子`:           `D:\音乐\子`,
		`D:\100%%音乐`:              `D:\100%音乐`,
	}
	for in, want := range cases {
		got, err := norm(t, in)
		if err != nil {
			t.Errorf("Normalize(%q) error: %v", in, err)
		} else if got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeErrors(t *testing.T) {
	cases := []string{
		``,
		`   `,
		`""`,
		`%不存在的变量%\Desktop`,
		`D:\音乐%未闭合`,
		`D:\音<乐`,
		`D:\音>乐`,
		`D:\音:乐`,
		`D:\音"乐`,
		`D:\音|乐`,
		`D:\音?乐`,
		`D:\音*乐`,
		`D:\CON`,
		`D:\nul.txt`,
		`D:\com1`,
		`\\NAS`,
		`\\NAS\`,
		`D:\...`,
	}
	for _, in := range cases {
		if got, err := norm(t, in); err == nil {
			t.Errorf("Normalize(%q) = %q, want error", in, got)
		} else if err.Error() == "" {
			t.Errorf("Normalize(%q) error message empty", in)
		}
	}
}

func TestResolveEnvCaseInsensitive(t *testing.T) {
	t.Setenv("NCM_TEST_DIR", `E:\测试`)
	got, err := Resolve(`%ncm_test_dir%\子目录`)
	if err != nil {
		t.Fatal(err)
	}
	if got != `E:\测试\子目录` {
		t.Errorf("Resolve = %q", got)
	}
}
