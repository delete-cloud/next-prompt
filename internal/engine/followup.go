package engine

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	englishModal  = `(?:can(?:'t)?|could(?:n't)?|will|won't|would(?:n't)?)`
	englishChange = `(?:delete|remove|drop|destroy|wipe|purge|deploy|release|publish|push|merge|disable|uninstall|stop|kill|restart|execute|apply|get rid of)`
)

var (
	detailInquiry     = regexp.MustCompile(`怎么|如何|为什么|为啥|哪[个些里种处项条边来]|什么(?:原因|影响|风险|后果|问题|区别|限制|条件|情况|依据|证据|代价)|有何|多少|多久|几倍`)
	capabilityInquiry = regexp.MustCompile(`(?:能|可以|支持|兼容|适用).{2,}(?:吗|么|呢)[?？]$|能不能|是否(?:能|可以|支持|兼容)`)
	// A shared topic alone must not let agent offers, preference prompts or
	// requests for permission masquerade as user questions.
	agentOffer = regexp.MustCompile(
		`(?:^|[，,；;])(?:那|还|现在|接下来|接着|下一步|所以)*(?:我(?:来|帮|给|替|可以|能|应该|该|需要|要)|(?:要|需要|希望|想让|是否由)我|打算|准备怎么|想要|希望|可以)|` +
			`由我|我来|我[帮给替为][你您]|您的|[你您](?:想|希望|要|更|倾向|偏好|打算|觉得|选|决定|需要)|帮您|` +
			`(?:要不要|需不需要|是否需要)我|(?:需要|希望|想让)我(?:来|怎么|如何|继续|再|先|做|改)|` +
			`(?:要不要|可以|能否|能不能|是否).{0,12}(?:开始|继续|执行|发布|上线|下线|部署|删|清理|提交|推送|合并|卸载|停用)|` +
			`(?i:\b(?:shall i|should i|would you|do you want|want me)\b)`)
	englishInquiry = regexp.MustCompile(`(?i)^(?:what|why|how|which|where|when|who|does|do|did|will|can|could|is|are|was|were|has|have|any)\b`)
	englishOffer   = regexp.MustCompile(
		`(?i)\b(?:(?:can|could|may|should|shall)\s+i|let\s+me|would\s+you|(?:do|will)\s+you\s+(?:want|approve|authorize)|` +
			`do\s+i\s+have\s+(?:your\s+)?(?:approval|permission|authorization)|i\s+can\s+(?:help|assist)|` +
			`is\s+it\s+ok(?:ay)?\s+to|(?:want|need)\s+me|anything\s+else|any\s+other\s+questions)\b`)

	// A command can start a request or follow a clause boundary. Require
	// an argument or end of question after the verb, not a list separator.
	englishRequest   = regexp.MustCompile(`(?i)^` + englishModal + ` (?:you|we) `)
	englishActionAsk = regexp.MustCompile(
		`(?i)(?:^|(?:, *(?:and )?|\band )(?:then )?)` +
			`(?:(?:please|first|safely|now|just|also|directly|go ahead and) )*` + englishChange + `(?: |[?？]$)`)
	englishInfinitive = regexp.MustCompile(`(?i)\bhow to ` + englishChange + `$`)
	englishPassiveAsk = regexp.MustCompile(
		`(?i)^(?:can(?:'t)?|could(?:n't)?) [\w.-]+(?: [\w.-]+){0,5} be (?:deleted|removed|dropped|destroyed|wiped|purged|deployed|released|` +
			`published|pushed|merged|disabled|uninstalled|stopped|killed|restarted|executed|applied)\b`)

	englishStop   = regexp.MustCompile(`^(?:the|an|and|or|but|if|then|than|as|of|on|in|at|by|from|to|for|with|about|into|this|that|these|those|it|its|you|your|we|our|me|my|they|them|their|there|be|been|being|had|should|would|may|might|not|no|so|still|also|just|now|next|more|other|some|all|work|done|ready)$`)
	englishTerm   = regexp.MustCompile(`[a-z]`)
	topicToken    = regexp.MustCompile(`[a-z0-9_]+`)
	itemReference = regexp.MustCompile(`[这那](?:[一二三四五六七八九十两几0-9]+)?[项条处段点组步]`)
)

// Only relax the question check for a specific inquiry tied to the
// preceding answer. Other checks (including voice and style-copy) still apply.
func isDetailFollowup(t, assistant string, cjkCount int) bool {
	if cjkCount == 0 {
		return isEnglishFollowup(strings.TrimSpace(t), assistant)
	}
	if cjkCount < 6 || strings.TrimSpace(assistant) == "" || agentOffer.MatchString(t) ||
		(!detailInquiry.MatchString(t) && !capabilityInquiry.MatchString(t)) {
		return false
	}
	// A reference to an item in a list may paraphrase it without reusing a
	// term verbatim, especially for configuration names in another language.
	if itemReference.MatchString(t) && (strings.Contains(assistant, "\n- ") || strings.Contains(assistant, "\n1.")) {
		return true
	}
	reply := strings.ToLower(stripURLs(assistant))
	if terms := topicToken.FindAllString(strings.ToLower(t), -1); len(terms) > 0 {
		for _, tok := range topicToken.FindAllString(reply, -1) {
			if len(tok) >= 2 && !isAllASCIIDigits(tok) && slices.Contains(terms, tok) {
				return true
			}
		}
	}
	// Shared Han bigrams give a cheap local cue, not a claim of entailment.
	var prev rune
	for _, r := range t {
		if unicode.Is(unicode.Han, prev) && unicode.Is(unicode.Han, r) {
			pair := string([]rune{prev, r})
			switch pair {
			case "问题", "影响", "风险", "情况", "原因", "处理", "什么", "哪些", "怎么", "如何", "现在", "可以", "需要", "一下", "这个", "那个", "还有", "是否", "直接", "还是", "已经", "一个", "具体":
			default:
				if strings.Contains(reply, pair) {
					return true
				}
			}
		}
		prev = r
	}
	return false
}

// Keep the English offer and stop-word rules out of mixed-language replies.
func isEnglishFollowup(t, assistant string) bool {
	t = strings.Join(strings.Fields(normalizeApostrophes(t)), " ")
	if strings.TrimSpace(assistant) == "" || !englishInquiry.MatchString(t) ||
		agentOffer.MatchString(t) || englishOffer.MatchString(t) ||
		englishPassiveAsk.MatchString(t) || len(word.FindAllStringIndex(t, 4)) < 4 {
		return false
	}
	if prefix := englishRequest.FindStringIndex(t); prefix != nil {
		request := t[prefix[1]:]
		for _, action := range englishActionAsk.FindAllStringIndex(request, -1) {
			// "how to stop and then restart" coordinates infinitives, whereas
			// "check the index and delete it" requests two independent actions.
			if request[action[0]] == ',' || !englishInfinitive.MatchString(strings.TrimSpace(request[:action[0]])) {
				return false
			}
		}
	}
	terms := topicToken.FindAllString(strings.ToLower(t), -1)
	for _, tok := range topicToken.FindAllString(strings.ToLower(stripURLs(assistant)), -1) {
		if len(tok) >= 2 && slices.Contains(terms, tok) && englishTerm.MatchString(tok) &&
			!englishInquiry.MatchString(tok) && !englishStop.MatchString(tok) {
			return true
		}
	}
	return false
}
