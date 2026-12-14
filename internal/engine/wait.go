package engine

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	waitEnd = `(?:` + pythonSpace + `|[.!。！~～])*$`
	zhTell  = `(?:再)?(?:告诉|通知|叫|汇报给?|跟)我(?:说)?(?:结果|结论|一声|一下)?`
)

var (
	waitAcknowledgements = append(strings.Fields("好 好的 行 嗯 收到 ok okay sure alright fine cool 那 那就 先"), "got it")
	zhWaitShort          = regexp.MustCompile(`^(?:先|继续)?等(?:着|等|一下|会儿)?(?:吧|再说)?` + waitEnd)
	zhWaitStart          = regexp.MustCompile(`^(?:先|继续)?等`)
	zhWaitDone           = regexp.MustCompile(`^(?:结果|完成|结束|回来|交回|回复|恢复|通过|过了|批准|出来|通知|好了|修好|修复|完)了?(?:后|之后|以后)?(?:再说|再看|再继续|继续|就行|就好|吧)?(?:` + zhTell + `)?` + waitEnd)
	zhWaitTell           = regexp.MustCompile(`^(?:跑完|好了|完成|结束|拉完|下完|同步完|有结果|出结果|做好|弄好|通过|过了)(?:了|后|之后|以后)?` + zhTell + waitEnd)
	enWaitStart          = regexp.MustCompile(`^(?:i'?ll |let'?s |we'?ll )?(?:just )?(?:keep )?wait(?:ing)?`)
	enTellStart          = regexp.MustCompile(`^(?:let me know|tell me|notify me|ping me|report back|update me|keep me posted)`)
	waitTrailing         = regexp.MustCompile(`^` + waitEnd)
)

func isEmptyWait(text string) bool {
	text = normalizeApostrophes(strings.ToLower(store.Trim(text)))
	if text == "" {
		return false
	}
	runes := []rune(text)
	reachable := make([]bool, len(runes)+1)
	reachable[0] = true
	for i, available := range reachable {
		if !available {
			continue
		}
		s := string(runes[i:])
		if matchesWait(s) {
			return true
		}
		// Every acknowledgement prefix can be reconsidered by Python's regexp,
		// including prefixes such as 好 when 好的 also matches.
		for _, ack := range waitAcknowledgements {
			if !strings.HasPrefix(s, ack) {
				continue
			}
			end := i + len([]rune(ack))
			reachable[end] = true
			for end < len(runes) && (store.IsSpace(runes[end]) || strings.ContainsRune(",，、.!！", runes[end])) {
				end++
				reachable[end] = true
			}
		}
	}
	return false
}

func matchesWait(s string) bool {
	if zhWaitShort.MatchString(s) || matchChineseGap(s, zhWaitTell) {
		return true
	}
	if prefix := zhWaitStart.FindString(s); prefix != "" {
		rest := strings.TrimPrefix(s, prefix)
		if matchChineseGap(rest, zhWaitDone) ||
			strings.HasPrefix(rest, "待") && matchChineseGap(strings.TrimPrefix(rest, "待"), zhWaitDone) {
			return true
		}
	}
	if prefix := enWaitStart.FindString(s); prefix != "" {
		return matchEnglishWait(strings.TrimPrefix(s, prefix), " for")
	}
	if prefix := enTellStart.FindString(s); prefix != "" {
		return matchEnglishWait(strings.TrimPrefix(s, prefix), " when", " once", " after", " if")
	}
	return false
}

func matchChineseGap(text string, suffix *regexp.Regexp) bool {
	r := []rune(text)
	for i := 0; i <= min(24, len(r)); i++ {
		rest := string(r[i:])
		if suffix.MatchString(rest) {
			return true
		}
		if i == len(r) || strings.ContainsRune("，,；;。\n", r[i]) ||
			store.HasPrefix(rest, "就", "然后", "并且") || strings.HasPrefix(rest, "再") && !strings.HasPrefix(rest, "再说") {
			break
		}
	}
	return false
}

func matchEnglishWait(rest string, prefixes ...string) bool {
	if waitTrailing.MatchString(rest) {
		return true
	}
	for _, prefix := range prefixes {
		if gap, ok := strings.CutPrefix(rest, prefix); ok && matchEnglishGap([]rune(gap)) {
			return true
		}
	}
	return false
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

func matchEnglishGap(r []rune) bool {
	for i := 0; i < min(30, len(r)); i++ {
		if strings.ContainsRune(",;.!?", r[i]) {
			break
		}
		if i > 0 && !isWord(r[i-1]) {
			for _, conjunction := range []string{"then", "and", "so", "but"} {
				end := i + len(conjunction)
				if end <= len(r) && string(r[i:end]) == conjunction && (end == len(r) || !isWord(r[end])) {
					return false
				}
			}
		}
		if waitTrailing.MatchString(string(r[i+1:])) {
			return true
		}
	}
	return false
}
