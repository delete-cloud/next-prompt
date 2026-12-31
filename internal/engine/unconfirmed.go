package engine

import (
	"regexp"
	"strings"
)

const changeVerb = `(?:执行|操作|下线|上线|发布|部署|删除|合并|推送|变更|停用|卸载)`

var (
	// Explicit grants stand on their own. A short assent needs a real
	// request for permission, not just a mention of (say) OAuth.
	grantAction     = regexp.MustCompile(`^(?:那就|现在)?(?:我(?:已(?:经)?)?)?(?:同意|批准|授权)(?:你|现在|直接|立即|开始|继续|按.{1,12}|本次|这次|这个){0,2}` + changeVerb)
	pendingApproval = regexp.MustCompile(
		`是否授权|请[你您]?(?:再|明确|单独)?(?:批准|授权|明确同意)|请[你您]同意|` +
			`(?:^|[^不无])(?:还需|仍需|等待|有待|需要|需|等)[你您](?:再|明确|单独)?(?:批准|授权|同意)|` +
			changeVerb + `(?:仍|还)?(?:需要?|等待?)(?:明确|单独)?(?:授权|批准|同意)|` +
			`(?:仍需|还需).{0,18}单独授权|明确回复.{0,6}(?:确认|同意)|是否同意.{0,8}` + changeVerb)
	assent       = regexp.MustCompile(`(?i)^(?:ok(?:ay)?|yes|好[的吧]?|没问题|可以|确认|继续|就按.{1,15}(?:来|做|办))$`)
	grantOnly    = regexp.MustCompile(`^(?:我(?:已(?:经)?)?)?(?:同意|授权|批准)$`)
	goAhead      = regexp.MustCompile(`^(?:可以|确认|直接|现在|立即|开始|继续)?(?:动手|` + changeVerb + `)(?:吧|了)?$`)
	prerequisite = regexp.MustCompile(changeVerb + `(?:之?[前后]|时)(?:[先再要有看需得请应会怎还能]|$)`)

	// A deferred target should not silently become part of destructive work.
	deferredScope        = regexp.MustCompile(`(?:暂时?|先|还|仍|保持)(?:不动|别动|不改|不删|保留|未动|没动)|(?:范围|计划)外|仅限`)
	destructiveExtension = regexp.MustCompile(`(?:也|一并|一起|顺便|顺手|同时|同步|连同|都)(?:直接|给我)?(?:[把将][^，,；;]{1,14})?(?:删|移除|清[空除理]|停用|关闭|关掉|卸载|下线|覆盖(?:[^率]|$))`)
	nonDirective         = regexp.MustCompile(`别|不要|不用(?:[^的]|$)|无需|不[必能应删]|不允许|禁止|避免|会不会|是否|有什么(?:风险|影响|后果)|有何|为什么`)

	// A report of success can skip a manual prerequisite. Check polarity
	// only in the clause containing the claim, not in a later instruction.
	manualCheck = regexp.MustCompile(
		`试试|试一下|试用|测一下|验证一下|(?:请[你您]?|等[你您]|先)(?:验证|检查)[^。！？\n]{0,36}(?:是否|能否|能不能|后再)|` +
			`请[你您]?确认[^。！？\n]{0,36}(?:是否|能否|能不能)[^。！？\n]{0,8}(?:正常|可用|能用|通过|生效)|` +
			`(?:确认|检查|验证)[^。！？\n]{0,36}后[，,]?(?:可以|再|才|就能|建议)`)
	tested         = regexp.MustCompile(`^(?:我)?(?:已(?:经)?)?(?:试|测|检查|验证|测试)(?:过了?|完了?|了)$`)
	checkQualifier = regexp.MustCompile(`^(?:如果|等|若|待|请|先|假如|要是|只要|帮我|看看|检查|验证一下|确认)|是否|能否|还没|没有|不|未`)
	reportsSuccess = regexp.MustCompile(`(?:可以了|好了|可用|能用|正常|验证通过|测试通过|没问题)了?$`)
)

// These are local suppression heuristics, never an authorization check.
func unconfirmedAction(t, assistant string) string {
	s := strings.TrimRight(strings.Join(strings.Fields(t), ""), ".")
	clauses := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("，,；;。！!", r) })
	for _, part := range clauses {
		if grantAction.MatchString(part) && !prerequisite.MatchString(part) {
			return "implied_approval"
		}
		if (grantOnly.MatchString(part) || goAhead.MatchString(part) || (len(clauses) == 1 && assent.MatchString(part))) &&
			pendingApproval.MatchString(assistant) {
			return "implied_approval"
		}
		if destructiveExtension.MatchString(part) && !nonDirective.MatchString(part) && deferredScope.MatchString(assistant) {
			return "scope_expansion"
		}
	}
	if claimsManualSuccess(clauses) && manualCheck.MatchString(assistant) {
		return "unverified_result"
	}
	return ""
}

func claimsManualSuccess(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	report := parts[0]
	if len(parts) > 1 && tested.MatchString(report) {
		report = parts[1]
		if strings.HasPrefix(report, "停用") || strings.HasPrefix(report, "卸载") || strings.HasPrefix(report, "关闭") {
			return !checkQualifier.MatchString(report)
		}
	}
	return reportsSuccess.MatchString(report) && !checkQualifier.MatchString(report)
}
