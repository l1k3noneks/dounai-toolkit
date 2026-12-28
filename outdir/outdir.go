// Package outdir 处理用户手动粘贴/输入的输出目录路径：
// 去空格与包裹引号、展开环境变量与 ~、相对路径转绝对、Windows 路径合法性校验。
// 逻辑按 Windows 路径语义实现且不依赖操作系统，可在任意平台单测。
package outdir

import (
	"fmt"
	"os"
	"strings"
)

// Clean 去除首尾空白和包裹的英文双引号（从资源管理器「复制文件地址」粘贴时常带引号）。
func Clean(raw string) string {
	s := strings.Trim(raw, " \t\r\n\ufeff")
	for len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.Trim(s[1:len(s)-1], " \t\r\n")
	}
	return s
}

// expandEnv 展开 %VAR% 形式的环境变量；%% 表示一个字面 %。
// 变量不存在或 % 未闭合时返回可读错误。
func expandEnv(s string, getenv func(string) (string, bool)) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		end := strings.IndexByte(s[i+1:], '%')
		if end < 0 {
			return "", fmt.Errorf("路径里的 %% 没有配对，请检查：%s", s)
		}
		name := s[i+1 : i+1+end]
		if name == "" {
			return "", fmt.Errorf("路径里有空的环境变量 %%%%：%s", s)
		}
		val, ok := getenv(name)
		if !ok {
			return "", fmt.Errorf("环境变量 %%%s%% 不存在，请检查拼写", name)
		}
		b.WriteString(val)
		i += end + 1
	}
	return b.String(), nil
}

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// validateSegment 校验单个路径段，返回清洗后的段（去掉尾部空格和点，Windows 会这样处理）。
func validateSegment(seg string) (string, error) {
	for _, r := range seg {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			return "", fmt.Errorf("路径里不能包含字符 %q：%s", r, seg)
		}
	}
	cleaned := strings.TrimRight(seg, " .")
	if cleaned == "" {
		return "", fmt.Errorf("路径段 %q 不合法", seg)
	}
	base := cleaned
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	if reservedNames[strings.ToUpper(base)] {
		return "", fmt.Errorf("%q 是 Windows 保留名称，不能用作文件夹名", seg)
	}
	return cleaned, nil
}

// splitRoot 把已统一为反斜杠分隔的路径拆成根与剩余部分。
// 返回的 root 形如 `C:\`、`\\server\share`；相对路径 root 为空。
func splitRoot(s string) (root, rest string, err error) {
	if strings.HasPrefix(s, `\\`) {
		parts := strings.SplitN(s[2:], `\`, 3)
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("网络路径格式不正确，应为 \\\\服务器\\共享名\\文件夹：%s", s)
		}
		root = `\\` + parts[0] + `\` + parts[1]
		if len(parts) == 3 {
			rest = parts[2]
		}
		return root, rest, nil
	}
	if len(s) >= 2 && s[1] == ':' && isDriveLetter(s[0]) {
		drive := strings.ToUpper(s[:1])
		rest = s[2:]
		// C:foo 这类盘符相对路径按该盘根目录理解（用户手打时通常是这个意思）
		rest = strings.TrimPrefix(rest, `\`)
		return drive + `:\`, rest, nil
	}
	if strings.HasPrefix(s, `\`) {
		// 根相对路径：根由调用方按当前目录补
		return `\`, s[1:], nil
	}
	return "", s, nil
}

func isDriveLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// joinSegments 把 rest 的各段叠到 base 段上，处理 . 与 ..，并逐段校验。
func joinSegments(base []string, rest string) ([]string, error) {
	segs := append([]string{}, base...)
	if rest == "" {
		return segs, nil
	}
	for _, seg := range strings.Split(rest, `\`) {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(segs) > 0 {
				segs = segs[:len(segs)-1]
			}
			continue
		}
		cleaned, err := validateSegment(seg)
		if err != nil {
			return nil, err
		}
		segs = append(segs, cleaned)
	}
	return segs, nil
}

// Normalize 把用户输入整理成规范的 Windows 绝对路径。
// cwd 用于解析相对路径，home 用于展开 ~，getenv 用于展开 %VAR%。
func Normalize(raw, cwd, home string, getenv func(string) (string, bool)) (string, error) {
	s := Clean(raw)
	if s == "" {
		return "", fmt.Errorf("输出目录不能为空，请粘贴或输入一个目录路径")
	}
	var err error
	if s, err = expandEnv(s, getenv); err != nil {
		return "", err
	}
	s = Clean(s)
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		if home == "" {
			return "", fmt.Errorf("无法确定用户主目录，~ 展开失败")
		}
		s = home + s[1:]
	}
	s = strings.ReplaceAll(s, "/", `\`)

	root, rest, err := splitRoot(s)
	if err != nil {
		return "", err
	}

	var base []string
	switch {
	case root == `\`:
		// 根相对：借当前目录的盘符/共享根
		cwdRoot, _, err := splitRoot(strings.ReplaceAll(cwd, "/", `\`))
		if err != nil || cwdRoot == "" || cwdRoot == `\` {
			return "", fmt.Errorf("无法确定当前盘符，请填写完整路径（如 D:\\音乐）")
		}
		root = cwdRoot
	case root == "":
		// 相对路径：叠到当前目录上
		cwdNorm := strings.ReplaceAll(Clean(cwd), "/", `\`)
		cwdRoot, cwdRest, err := splitRoot(cwdNorm)
		if err != nil || cwdRoot == "" || cwdRoot == `\` {
			return "", fmt.Errorf("无法确定当前目录，请填写完整路径（如 D:\\音乐）")
		}
		root = cwdRoot
		if base, err = joinSegments(nil, cwdRest); err != nil {
			return "", err
		}
	}

	segs, err := joinSegments(base, rest)
	if err != nil {
		return "", err
	}
	if len(segs) == 0 {
		return root, nil
	}
	joined := strings.Join(segs, `\`)
	if strings.HasSuffix(root, `\`) {
		return root + joined, nil
	}
	return root + `\` + joined, nil
}

// Resolve 用当前进程的实际环境解析用户输入。
func Resolve(raw string) (string, error) {
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	// Windows 环境变量名不区分大小写，这里手工做不敏感查找，跨平台行为一致。
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			env[strings.ToUpper(kv[:eq])] = kv[eq+1:]
		}
	}
	getenv := func(name string) (string, bool) {
		v, ok := env[strings.ToUpper(name)]
		return v, ok
	}
	return Normalize(raw, cwd, home, getenv)
}
