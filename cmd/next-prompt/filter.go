package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const pythonSpace = `[\t\n\v\f\r\x1c-\x1f \x85\p{Z}]`

func isSpace(r rune) bool  { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }
func trim(s string) string { return strings.TrimFunc(s, isSpace) }

func clip(s string, head, tail int) string {
	if utf8.RuneCountInString(s) <= head+tail+20 {
		return s
	}
	r := []rune(s)
	tailAt := len(r) - tail
	if tail == 0 {
		tailAt = 0 // Python's s[-0:] is s[0:].
	}
	return fmt.Sprintf("%s\n…[+%d chars]…\n%s", string(r[:head]), len(r)-head-tail, string(r[tailAt:]))
}

func runePrefix(s string, count int) string {
	for pos := range s {
		if count == 0 {
			return s[:pos]
		}
		count--
	}
	return s
}

var promptWrappers = []*regexp.Regexp{
	regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`),
	regexp.MustCompile(`(?s)<message-quote>.*?</message-quote>`),
	regexp.MustCompile(`</?USER_REQUEST>`),
	regexp.MustCompile(`(?s)<pasted_content[^>]*>.*?</pasted_content[^>]*>`),
	regexp.MustCompile(`(?s)\n*Use the available Lody MCP tools when relevant\..*$`),
	regexp.MustCompile(`\[(@[^\]]*)\]\((?:lody|session)://[^)]*\)`),
}

func cleanPrompt(s string) string {
	replacements := [...]string{"", "", "", "[pasted]", "", "$1"}
	for i, re := range promptWrappers {
		s = re.ReplaceAllString(s, replacements[i])
	}
	return trim(s)
}

var (
	machinePrompt    = regexp.MustCompile(`^<[a-zA-Z_-]+[ >]|^\[(T3 Code: this message came through T3 Code's tools|Lody\] This message was sent by another)|^The results returned by delegated work follow\.`)
	interAgentPrompt = regexp.MustCompile(`^\[Lody\] This message was sent by another agent`)
)

func isInterAgentPrompt(raw string) bool {
	return interAgentPrompt.MatchString(cleanPrompt(raw))
}

func promptClass(raw string) string {
	clean := cleanPrompt(raw)
	switch {
	case clean == "":
		return "empty"
	case strings.HasPrefix(clean, "/"):
		return "slash"
	case machinePrompt.MatchString(clean), strings.Contains(raw, "<task-notification>"):
		return "machine"
	case utf8.RuneCountInString(clean) <= 60:
		return "short"
	case utf8.RuneCountInString(clean) <= 240:
		return "medium"
	default:
		return "long"
	}
}

var nextTag = regexp.MustCompile(`(?s)<next>(.*?)</next>`)

func cleanModelText(s string) string {
	s = trim(s)
	if matches := nextTag.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		s = trim(matches[len(matches)-1][1])
	} else if i := strings.LastIndex(s, "<next>"); i >= 0 {
		s = trim(s[i+len("<next>"):])
	}
	first, start := utf8.DecodeRuneInString(s)
	last, end := utf8.DecodeLastRuneInString(s)
	if start+end <= len(s) && strings.ContainsRune("\"'“‘「\x60", first) &&
		strings.ContainsRune("\"'”’」\x60", last) {
		s = trim(s[start : len(s)-end])
	}
	return s
}

var (
	allowedSingle  = strings.Fields("yes yeah yep yup y ok okay no nope continue go proceed push commit deploy merge stop retry check test run rebase ship lgtm next again undo")
	evaluative     = regexp.MustCompile(`(?i)\b(thanks|thank you|looks good|sounds good|that works|that worked|that's all|nice|great|perfect|makes sense|awesome|excellent)\b|谢谢|感谢|太好了|完美|辛苦|厉害|明白了|懂了`)
	agentVoice     = regexp.MustCompile(`(?i)^(let me|i'll|i've|i'm|i can|i would|i think|i notice|here's|here is|here are|that's|this is|this will|you can|you should|you could|sure,|of course|certainly)\b|^(让我|我来|我会|我将|我可以|我已(?:经)?(?:(?:帮|为|替)[你您]|完成|修复|修好|修改|改好|更新|提交|推送|合并|创建|新建|添加|新增|补充|补齐|实现|重构|优化|调整|移除|删除|清理|回滚|发布|发版|部署|生成|写入|整理|处理|排查|解决|将)|我先|我建议|你可以|您可以|你应该|当然|以下是|这是)`)
	mdHeading      = regexp.MustCompile(`^#+\s`)
	optionReply    = regexp.MustCompile(`^(?:[1-9]|[A-Fa-f])[.)]?$`)
	choiceCue      = regexp.MustCompile(`(?i)选项|方案\s*[A-Fa-f1-9]|请选择|选\s*[A-Fa-f1-9]|(?:^|[^A-Za-z0-9])(?:[A-Fa-f]|[1-9])\s*还是\s*(?:[A-Fa-f]|[1-9])(?:$|[^A-Za-z0-9])|\boption\s+[A-Fa-f1-9]\b|\b(?:choose|pick|select)\s+(?:one|an?\s+option|between|from|option\s+[A-Fa-f1-9])\b|\bwhich\s+(?:one|option|approach|way|path)\b|\b(?:[A-Fa-f]|[1-9])\s+or\s+(?:[A-Fa-f]|[1-9])\b`)
	optionListLine = regexp.MustCompile(`^\s*(?:[-*]\s+)?(?:(?:\(?[1-9][.)、:：])|(?:\(?[A-Fa-f][.)、:：])|[①-⑨])\s*\S`)
	cjk            = regexp.MustCompile(`[\x{3400}-\x{9fff}\x{3040}-\x{30ff}\x{ac00}-\x{d7af}]`)
	word           = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9_./'\-]*`)
	label          = regexp.MustCompile(`^(suggestion|prediction|next|user|next message)` + pythonSpace + `*[:：]`)
	asks           = regexp.MustCompile(`(?i)[?？]|还是|要不要|是否|需不需要|要我|\bor\b|\bshould i\b|\bshall i\b|\bdo you want\b`)
	zhQuestion     = regexp.MustCompile(`(?:[吗呢么]|不|没|(?:对|是)吧)[?？]+$|怎么|如何|为什么|为啥|咋|什么|啥|哪(?:里|儿|个|些|边|种|版|层|步|台|套|条|块|项|处|家)?|到哪|在哪|哪[一二三四五六七八九十两几]|多少|多久|多长|谁|百分之几|第几|几(?:个|倍|次|轮|步|项|天|秒|分|层|台)[?？]|还是|要不要|是否|要我|需要我|帮您|还有(?:别的|其他|其它)|还要|还需|是不是|有没有|能不能|会不会|行不行|对不对|好不好|可不可以|需不需要|应不应该|包不包含|算不算|够不够|成不成|^(?:要|需要)(?:继续|提交|推送|合并|开始|重跑|现在|顺便)|(?:(?:改|写|修|做|跑|更|装|配|测|编)(?:好|完)了|可以(?:提交|推送|合并|发布|发版|开始|继续)了)[^?？]*[?？]+$`)
	enQuestion     = regexp.MustCompile(`(?i)^(?:what|why|how|where|when|which|who|whom|whose|is|are|was|were|do|does|did|can|could|will|would|should|shall|may|might|have|has|had|want\s+me|need\s+me)\b|\b(?:or\s+not|right|correct|should\s+i|shall\s+i|do\s+you\s+want|would\s+you\s+like|want\s+me\s+to)\b[?？]*$`)
	enTentative    = regexp.MustCompile(`(?i)^(?:(?:i\s+guess|my\s+guess(?:\s+is)?|maybe|perhaps|probably|around|about)\b|~?\d|[①-⑩]|[1-9][.)])`)
	// The user announcing their own next step; see is_self_action in the Python core.
	selfAction = regexp.MustCompile(`(?i)^(?:(?:好的?|行|嗯|ok(?:ay)?|可以|那(?:就|我)?)[，,、 ]*)*[^，,。；;!?！？了过]{0,12}?我(?:自己|先|再|这就|马上)?(?:去|来)?[^，,。；;!?！？了过你]{0,14}?(?:试|看|测|查|弄|跑|点|按|确认|断电|重启|停)[^，,。；;!?！？了过你]{0,16}[。.!！~]*$|^(?:ok,? )?i'?ll (?:go |just )?(?:try|test|check|look)[^,;.!?]*[.!]?$`)
	selfKeep   = regexp.MustCompile(`帮我|给我|发我|提醒我|告诉我|叫我|请|你|[吗呢的][。.!！~]*$`)
	lineBreak  = regexp.MustCompile(`\r\n|[\n\r\v\f\x1c-\x1e\x85\x{2028}\x{2029}]`)
)

func agentAsks(assistant string) bool {
	lines := lineBreak.Split(trim(assistant), -1)
	last := []rune(lines[len(lines)-1])
	return asks.MatchString(string(last[max(0, len(last)-200):]))
}

func assistantOffersOptions(assistant string) bool {
	r := []rune(trim(assistant))
	tail := string(r[max(0, len(r)-600):])
	if choiceCue.MatchString(tail) {
		return true
	}
	if !asks.MatchString(tail) {
		return false
	}
	listed := 0
	for _, line := range lineBreak.Split(tail, -1) {
		if optionListLine.MatchString(line) {
			listed++
			if listed >= 2 {
				return true
			}
		}
	}
	return false
}

func isOptionReply(t, assistant string) bool {
	return optionReply.MatchString(trim(t)) && assistantOffersOptions(assistant)
}

func isSelfAction(t string) bool {
	t = trim(t)
	return t != "" && selfAction.MatchString(t) && !selfKeep.MatchString(t)
}

// isFilteredQuestion distinguishes open/role-flipped questions back to the agent or user
// ("要继续吗？", "CI 过了吗？", "Should I commit?") from tentative user answers, numeric guesses,
// and softened directives that carry a trailing question mark ("①我猜3倍，②能到70%？", "要不直接提 PR？").
func isFilteredQuestion(t string, cjkCount int) bool {
	s := trim(t)
	if !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "？") {
		return false
	}
	if cjkCount == 0 {
		return !enTentative.MatchString(s) || enQuestion.MatchString(s)
	}
	return zhQuestion.MatchString(s) || enQuestion.MatchString(s)
}

func hasMultipleSentences(s string) bool {
	previous := rune(0)
	space := false
	for _, r := range s {
		if isSpace(r) {
			space = true
			continue
		}
		if strings.ContainsRune("。！？", previous) || space && strings.ContainsRune(".!?", previous) {
			return true
		}
		previous, space = r, false
	}
	return false
}

func hasPrefix(s string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func includes(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func filterReason(t, assistant string) string {
	if t == "" {
		return "empty"
	}
	low := trim(strings.ToLower(t))
	first, _ := utf8.DecodeRuneInString(t)
	last, _ := utf8.DecodeLastRuneInString(t)
	switch {
	case includes([]string{"none", "none.", "nothing", "(none)", "[none]", "n/a"}, low),
		strings.Contains(low, "no suggestion"), strings.Contains(low, "stay silent"):
		return "none"
	case strings.ContainsRune("([（【", first) && strings.ContainsRune(")]）】", last):
		return "meta"
	case strings.Contains(t, "\n"), strings.Contains(t, "**"), mdHeading.MatchString(t), hasPrefix(t, "- ", "* "):
		return "formatting"
	case label.MatchString(low):
		return "label"
	case hasPrefix(low, "api error", "error:", "prompt is too long", "request timed out"):
		return "error_text"
	}
	cjkCount, words := len(cjk.FindAllStringIndex(t, -1)), len(word.FindAllStringIndex(t, -1))
	switch {
	case utf8.RuneCountInString(t) > 100 || words*5+cjkCount*2 > 60:
		return "too_long"
	case cjkCount == 0 && words < 2 && !includes(allowedSingle, strings.Trim(low, ".!")) && !strings.HasPrefix(t, "/") && !isOptionReply(t, assistant):
		return "too_few_words"
	case hasMultipleSentences(t):
		return "multi_sentence"
	case isFilteredQuestion(t, cjkCount):
		return "question"
	case evaluative.MatchString(t):
		return "evaluative"
	case agentVoice.MatchString(t):
		return "agent_voice"
	case isEmptyWait(t) && !agentAsks(assistant):
		return "empty_wait"
	case isSelfAction(t) && !agentAsks(assistant):
		return "self_action"
	default:
		return ""
	}
}
