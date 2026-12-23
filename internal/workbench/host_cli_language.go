package workbench

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/uilocale"
)

// The terminal follows the host interface preference, independently of the
// guest locale. Only Cage messages go through this catalog, never guest bytes.
type cliMessages map[string]string

//go:embed host_cli_messages.json
var cliCatalog []byte

var cliLanguages = func() map[string]cliMessages {
	var languages map[string]cliMessages
	if err := json.Unmarshal(cliCatalog, &languages); err != nil {
		panic(err)
	}
	return languages
}()

func hostCLIMessages(profile string) cliMessages {
	return cliLanguages[uilocale.Load(profile).Active(uilocale.Host())]
}

// HostCLIText lets the command entry point render its own messages before
// connecting to the workbench, including errors in the command line itself.
func HostCLIText(profile string) func(string) string {
	return hostCLIMessages(profile).text
}

func (m cliMessages) text(source string) string {
	if translated, ok := m[source]; ok {
		return translated
	}
	if source == errTerminalLimit.Error() {
		if format, ok := m[terminalLimitMessage]; ok {
			return fmt.Sprintf(format, terminalLimit)
		}
	}
	if label, detail, ok := strings.Cut(source, "："); ok {
		switch label {
		case "项目目录无法访问", "无法验证项目目录的读写权限":
			if format, ok := m[label+"：%s"]; ok {
				return fmt.Sprintf(format, detail)
			}
		}
	}
	return source
}

type cliDisplayError struct {
	error
	message string
}

func (e cliDisplayError) Error() string { return e.message }
func (e cliDisplayError) Unwrap() error { return e.error }

func (m cliMessages) displayError(err error) error {
	if err == nil || m == nil {
		return err
	}
	if translated := m.text(err.Error()); translated != err.Error() {
		return cliDisplayError{err, translated}
	}
	return err
}

// cliDetail extracts the single %s field from a controller message. Match
// both ends so an unrelated diagnostic stays intact.
func cliDetail(message, format string) (string, bool) {
	prefix, suffix, _ := strings.Cut(format, "%s")
	rest, ok := strings.CutPrefix(message, prefix)
	if !ok {
		return "", false
	}
	return strings.CutSuffix(rest, suffix)
}

// Jobs carry a redacted diagnostic in the controller's language. Translate
// known report fields at the CLI boundary without altering the shared job.
func (m cliMessages) networkError(message string) string {
	if m == nil {
		return message
	}
	const missing = "联网检查缺少有效证据：%s的记录缺失、过期或不完整。请重新检测；仍失败时在设置中导出诊断包。外网保持关闭。"
	if title, ok := cliDetail(message, missing); ok {
		return fmt.Sprintf(m.text(missing), m.text(title))
	}
	body, ok := strings.CutPrefix(message, "联网检查未通过：")
	if !ok {
		return message
	}
	body, ok = strings.CutSuffix(body, "。外网保持关闭。")
	if !ok {
		return message
	}
	check, body, ok := strings.Cut(body, "。")
	if !ok {
		return message
	}
	evidence, remedy, ok := strings.Cut(body, "。")
	if !ok {
		return message
	}
	// A remedy can contain two sentences. If the first split didn't give
	// us a known remedy, keep the full multi-sentence evidence instead.
	if _, known := m[remedy]; !known {
		index := strings.LastIndex(body, "。")
		evidence, remedy = body[:index], body[index+len("。"):]
	}
	return fmt.Sprintf(m.text("联网检查未通过：%s。%s。%s。外网保持关闭。"), m.checkResult(check), m.evidence(evidence), m.text(remedy))
}

func (m cliMessages) checkResult(check string) string {
	if result, ok := m[check]; ok {
		return result
	}
	for _, state := range []string{"未通过", "未能确认"} {
		if title, ok := strings.CutSuffix(check, state); ok {
			if name, known := m[title]; known {
				return fmt.Sprintf(m.text("%s"+state), name)
			}
		}
	}
	return check
}

func (m cliMessages) evidence(source string) string {
	const incomplete = "出口采样不完整，无法确认配置范围（%s）"
	if list, ok := cliDetail(source, incomplete); ok {
		samples := strings.Split(list, "；")
		for i, sample := range samples {
			name, reason, found := strings.Cut(sample, "：")
			if !found {
				return source
			}
			samples[i] = fmt.Sprintf(m.text("%s：%s"), m.text(name), m.sampleReason(reason))
		}
		return fmt.Sprintf(m.text(incomplete), strings.Join(samples, ". "))
	}
	const proxy = "环境未能完成代理出口查询（检测通道 HTTP %s），尚不能确认代理连接可用"
	if result, ok := cliDetail(source, proxy); ok {
		status, detail, _ := strings.Cut(result, "，")
		summary := fmt.Sprintf(m.text(proxy), status)
		if detail != "" {
			summary += ". " + m.text(detail)
		}
		return summary
	}
	prefix := ""
	if rest, ok := strings.CutPrefix(source, "终端已取得出口 IP。"); ok {
		prefix, source = m.text("终端已取得出口 IP。"), rest
	}
	if status, ok := strings.CutPrefix(source, "DNS 检测通道返回 HTTP "); ok {
		return prefix + fmt.Sprintf(m.text("DNS 检测通道返回 HTTP %s"), status)
	}
	return prefix + m.probeReason(source)
}

func (m cliMessages) sampleReason(reason string) string {
	const httpStatus = "检测通道返回 HTTP %s，未取得出口地址"
	if status, ok := cliDetail(reason, httpStatus); ok {
		code, detail, found := strings.Cut(status, "（")
		result := fmt.Sprintf(m.text(httpStatus), code)
		if found {
			result += ". " + m.text(strings.TrimSuffix(detail, "）"))
		}
		return result
	}
	const failed = "读取采样失败：%s。请重新检测。"
	if detail, ok := cliDetail(reason, failed); ok {
		return fmt.Sprintf(m.text(failed), m.text(detail))
	}
	return m.probeReason(reason)
}

func (m cliMessages) probeReason(reason string) string {
	for _, format := range []string{"客机检测未返回完整结果：%s", "浏览器检测未返回完整结果：%s"} {
		if detail, ok := cliDetail(reason, format); ok {
			if code, ok := strings.CutPrefix(detail, "检测程序退出码 "); ok {
				return fmt.Sprintf(m.text(format), fmt.Sprintf(m.text("检测程序退出码 %s"), code))
			}
			return fmt.Sprintf(m.text(format), m.text(detail))
		}
	}
	return m.text(reason)
}
