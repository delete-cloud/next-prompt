package engine

import (
	"regexp"
	"slices"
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
	// Keep word boundaries for English. Context and reply may use different languages.
	context := englishClauses(assistant)
	pending := pendingApproval.MatchString(assistant) || hasPositiveClause(context, approvalRequest)
	manual := manualCheck.MatchString(assistant) || hasPositiveClause(context, manualRequest)

	s := strings.TrimRight(strings.Join(strings.Fields(t), ""), ".")
	clauses := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("，,；;。！!", r) })
	for _, part := range clauses {
		if grantAction.MatchString(part) && !prerequisite.MatchString(part) {
			return "implied_approval"
		}
		if (grantOnly.MatchString(part) || goAhead.MatchString(part) || (len(clauses) == 1 && assent.MatchString(part))) && pending {
			return "implied_approval"
		}
		if destructiveExtension.MatchString(part) && !nonDirective.MatchString(part) && deferredScope.MatchString(assistant) {
			return "scope_expansion"
		}
	}
	if manual && claimsManualSuccess(clauses) {
		return "unverified_result"
	}
	return englishUnconfirmedAction(englishClauses(t), context, pending, manual)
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

const destructiveVerb = `(?:delete|remove|drop|wipe|purge|disable|uninstall|destroy|get rid of)`

var (
	englishAction   = regexp.MustCompile(`^` + englishChange + `\b`)
	manualQualifier = regexp.MustCompile(`^(?:please |check |verify |confirm |once |when |until |after |before |whether |does |is |can |what |how |why )|\b(?:if|whether)\b`)
	englishQuotes   = strings.NewReplacer("’", "'", "‘", "'", "“", `"`, "”", `"`)
	englishNegation = regexp.MustCompile(`\b(?:not|never|no|without)\b|n't\b`)
	requestNegation = regexp.MustCompile(`(?:\b(?:no|not|never|without|no longer|no need to)|n't)(?: actually| really| explicitly)?$`)
	approvalRequest = regexp.MustCompile(
		`\b(?:needs?|await(?:ing|s)?|requires?|waiting (?:for|on)) your (?:explicit )?(?:approval|authorization|sign[- ]off)\b|` +
			`^please approve$|(?:^|\bplease |\b(?:can|will|do|could) you )(?:approve|authorize) (?:this|the) (?:production )?(?:deploy(?:ment)?|release|change|rollback|deletion)\b`)
	explicitGrant = regexp.MustCompile(
		`^(?:i (?:approve|authorize)|you have my (?:approval|authorization)|i give (?:you )?my approval)\b|` +
			`^(?:approved|authorized) (?:to |for )?` + englishChange + `\b`)
	englishAssent = regexp.MustCompile(
		`^(?:yes|ok(?:ay)?|approved|authorized|go ahead|proceed|do it|ship it|deploy it|continue)(?: now| please)?$|` +
			`^(?:go ahead and |proceed (?:with |to )?|yes )` + englishChange + `\b`)
	destructiveAsk = regexp.MustCompile(
		`^(?:(?:can|could|will|would) you )?(?:(?:please|also|just|now|then|go ahead and) )*` +
			destructiveVerb + ` (.+)$`)
	destructiveOffer = regexp.MustCompile(`^(?:(?:do you )?want me to|would you like me to|should i|shall i) (?:also |go ahead and )?` + destructiveVerb + ` (.+)$`)
	offerPronoun     = regexp.MustCompile(`^(?:it|them|those|these|both|all)(?: of (?:it|them))?(?: (?:too|now|also|as well|please))?$`)
	offerKeep        = regexp.MustCompile(` (?:and|but) (?:then )?(?:keep|preserve|retain|leave) `)
	objectModifier   = regexp.MustCompile(`^(?:old|new|legacy|test|current|existing|other|same|too|also|only|original|previous|unused)$`)
	nextPredicate    = regexp.MustCompile(
		` (?:and|but) (?:then )?(?:deleted|removed|changed|updated|disabled|uninstalled|modified|cleaned|moved|` +
			`added|created|fixed|replaced|renamed|refactored|introduced|implemented|wrote|rewrote)\b`)
	keptObject = regexp.MustCompile(`\b(?:keep|kept|preserve|preserved|retain|retained|leave|(?:didn't|did not|don't|do not) (?:touch|delete|remove|modify|change)) (.+)$`)
	// "left" needs a preservation cue: it can also introduce a TODO or remaining step.
	leftObject    = regexp.MustCompile(`\bleft (.+?) (?:untouched|intact|unchanged|alone|in place|as is|for now)\b`)
	keptPassive   = regexp.MustCompile(`\b(?:was|were|is|are) (?:kept|retained|preserved|left in place|left as is)\b`)
	keptState     = regexp.MustCompile(`\b(?:untouched|intact|unchanged|out of scope|off limits|left alone|not (?:touched|modified|deleted|removed)|deferred|excluded|preserved|retained|kept)\b`)
	manualRequest = regexp.MustCompile(
		`(?:\bplease |\b(?:can|could|once|after|when) you )(?:try|test|verify)\b|` +
			`(?:^|\bplease |\b(?:can|could|once|after|when) you )(?:try|test|verify|check|confirm) (?:it|this|that|whether|if|manually|the|your|on)\b`)
	manualSuccess = regexp.MustCompile(`\b(?:works|worked|working|passed|verified|confirmed|successful|fixed|all good|tested successfully)(?: now| fine| correctly| as expected| locally| on my end)*$`)
	manualReport  = regexp.MustCompile(`^(?:i |i've )?(?:tested|tried|checked|verified)(?: it| this)?(?: manually)?$`)
)

func englishClauses(s string) []string {
	s = strings.ToLower(englishQuotes.Replace(s))
	parts := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(",;.!?，；。！？\n", r) })
	for i, part := range parts {
		parts[i] = strings.Trim(strings.Join(strings.Fields(part), " "), `" `)
	}
	return parts
}

func hasPositiveClause(context []string, pattern *regexp.Regexp) bool {
	for _, part := range context {
		// Negation must govern this request, not another action in the sentence.
		for _, match := range pattern.FindAllStringIndex(part, -1) {
			if !requestNegation.MatchString(strings.TrimSpace(part[:match[0]])) {
				return true
			}
		}
	}
	return false
}

// Compare the requested object only with the part describing what was kept.
// "Removed imports and kept backups" must not put imports out of scope.
func matchesDeferredObject(object string, context []string) bool {
	terms := topicToken.FindAllString(object, -1)
	// Later offers reopen only the named object, not every deferred target.
	for i := len(context) - 1; i >= 0; i-- {
		part := context[i]
		if offer := destructiveOffer.FindStringSubmatch(part); offer != nil {
			// In "delete X and keep Y", Y remains protected even if X is a pronoun.
			objects := offerKeep.Split(offer[1], 2)
			if len(objects) == 2 && sharesObjectTerm(terms, objects[1]) {
				return true
			}
			if offerPronoun.MatchString(objects[0]) {
				return false
			}
			offered := topicToken.FindAllString(objects[0], -1)
			terms = slices.DeleteFunc(terms, func(tok string) bool { return slices.Contains(offered, tok) })
			continue
		}
		var kept string
		if passive := keptPassive.FindStringIndex(part); passive != nil {
			kept = part[:passive[0]]
		} else if match := keptObject.FindStringSubmatch(part); match != nil {
			// Keep coordinated objects ("logs and backups") until a new predicate.
			kept = nextPredicate.Split(match[1], 2)[0]
		} else if match := leftObject.FindStringSubmatch(part); match != nil {
			kept = match[1]
		} else if state := keptState.FindStringIndex(part); state != nil {
			kept = part[:state[0]]
		} else if deferredScope.MatchString(part) {
			kept = part
		}
		if sharesObjectTerm(terms, kept) {
			return true
		}
	}
	return false
}

func sharesObjectTerm(terms []string, kept string) bool {
	for _, tok := range topicToken.FindAllString(kept, -1) {
		if len(tok) >= 2 && englishTerm.MatchString(tok) && !englishStop.MatchString(tok) &&
			!objectModifier.MatchString(tok) && slices.Contains(terms, tok) {
			return true
		}
	}
	return false
}

func englishUnconfirmedAction(parts, context []string, pending, manual bool) string {
	for i, part := range parts {
		if englishNegation.MatchString(part) || strings.HasPrefix(part, "if ") {
			continue
		}
		nextAction := i+1 < len(parts) && englishAction.MatchString(parts[i+1])
		if explicitGrant.MatchString(part) || (pending && englishAssent.MatchString(part)) ||
			(part == "approved" && nextAction) {
			return "implied_approval"
		}
		if m := destructiveAsk.FindStringSubmatch(part); m != nil && matchesDeferredObject(m[1], context) {
			return "scope_expansion"
		}
		if manual && !manualQualifier.MatchString(part) && (manualSuccess.MatchString(part) ||
			(manualReport.MatchString(part) && nextAction)) {
			return "unverified_result"
		}
	}
	return ""
}
