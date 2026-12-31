package engine

import (
	"strings"
	"testing"
)

func TestDetailFollowup(t *testing.T) {
	const reply = "准备迁移缓存，旧索引会保留。新版可以使用 Vecto 客户端。"
	for _, tc := range []struct{ text, reply, want string }{
		{"旧索引一直留着有什么风险？", reply, ""},
		{"怎么确认缓存没有遗漏记录？", reply, ""},
		{"旧索引为什么要清理？", reply, ""},
		{"缓存需要多久才能清理完？", reply, ""},
		{"能不能共用同一个 Vecto 实例？", reply, ""},
		{"两端能共用同一个 Vecto 实例吗？", reply, ""},
		{"这几项哪些需要我自己核对？", "步骤如下\n1. 下载\n2. 验签", ""},
		{"现在进度如何？", reply, "question"},
		{"CI 过了吗？", reply, "question"},
		{"磁盘故障有什么影响？", reply, "question"},
		{"旧索引一直留着有什么风险？", "", "question"},
		{"旧索引一直留着有什么风险？", "  ", "question"},
		{"要我继续吗？", reply, "question"},
		{"要我帮你看看哪些缓存能删吗？", reply, "question"},
		{"你更希望缓存怎么迁移？", reply, "question"},
		{"缓存需要我怎么处理？", reply, "question"},
		{"我可以帮你查缓存有哪些问题吗？", reply, "question"},
		{"可以直接删除旧索引吗？", reply, "question"},
		{"旧索引可以由我来删除吗？", reply, "question"},
		{"还有什么问题吗？", "缓存问题已经修复。", "question"},
		{"可以把旧索引删了吗？", reply, "question"},
		{"可以开始迁移缓存了吗？", reply, "question"},
		{"您的客户端是哪个版本？", reply, "question"},
		{"打算怎么迁移缓存？", reply, "question"},
		{"哪些缓存要迁移？备份了吗？", reply, "multi_sentence"},
		{strings.Repeat("缓存", 16) + "有什么影响？", reply, "too_long"},
		{"谢谢，缓存迁移有什么风险？", reply, "evaluative"},
	} {
		if got := FilterReason(tc.text, tc.reply); got != tc.want {
			t.Errorf("FilterReason(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestEnglishDetailFollowup(t *testing.T) {
	const reply = "The old index still exists. Run the tests before committing."
	for _, tc := range []struct{ text, reply, want string }{
		{"Can you explain the old index migration?", reply, ""},
		{"Can you explain why the index merge failed?", reply, ""},
		{"Will we lose data if we delete the old index?", reply, ""},
		{"Can you show the index release notes?", reply, ""},
		{"Can you explain how to stop and restart the index service?", reply, ""},
		{"Can you explain how to stop and then restart the index?", reply, ""},
		{"Will the lock be released if the worker crashes?", "The worker holds the lock.", ""},
		{"Will the old index be deleted automatically?", reply, ""},
		{"Which index jobs run on push, merge, or release?", reply, ""},
		{"Why did the index service stop and restart?", reply, ""},
		{"Which clients still read the old index?", reply, ""},
		{"Why did the migration fail?", "The migration failed.", ""},
		{"Any getUser references left in strings, docs or configs?", "Renamed getUser to lookupUser.", ""},
		{"Can older clients use this API?", "The API was updated.", ""},
		{"Which clients still read the old index?", "", "question"},
		{"What caused the migration failure?", reply, "question"},
		{"How does this work with the importer?", "This is the plan for you to work with.", "question"},
		{"Why did the migration fail?", "See https://example.org/migration", "question"},
		{"Which tests failed on 123?", "Build 123 completed.", "question"},
		{"Why?", reply, "too_few_words"},
		{"Ready?", reply, "too_few_words"},
		{"Done?", reply, "too_few_words"},
		{"Which index failed?", reply, "question"},
		{"Anything else?", reply, "question"},
		{"CI passed?", "CI passed.", "question"},
		{"What next?", "Next step.", "question"},
		{"Should I delete the old index?", reply, "question"},
		{"Want me to commit?", "Ready to commit.", "question"},
		{"Can I run the tests?", reply, "question"},
		{"May I run the tests?", reply, "question"},
		{"Shall I run the tests?", reply, "question"},
		{"Would you like the tests run?", reply, "question"},
		{"Do you want the old index deleted?", reply, "question"},
		{"Do I have your approval to delete the old index?", reply, "question"},
		{"Do you approve deleting the old index?", reply, "question"},
		{"Will you want the old index deleted?", reply, "question"},
		{"Is there anything I can help with on rollback?", "Rollback is available.", "question"},
		{"Is it ok to delete the old index?", reply, "question"},
		{"Can we delete the old index now?", reply, "question"},
		{"Can't we delete the old index now?", reply, "question"},
		{"Can you get rid of the old index?", reply, "question"},
		{"Can the old index be deleted now?", reply, "question"},
		{"Can you please just remove the index?", reply, "question"},
		{"Could you now also disable the index?", reply, "question"},
		{"Can you explain the index and then delete it?", reply, "question"},
		{"Can you explain the index, then remove it?", reply, "question"},
		{"Can you explain the index, also delete it?", reply, "question"},
		{"Can you delete the old index now?", reply, "question"},
		{"Can you delete, then recreate the index?", "The old index still exists.", "question"},
		{"Can you first delete the old index?", reply, "question"},
		{"Can you safely delete the old index?", reply, "question"},
		{"Can you check the index and delete it?", reply, "question"},
		{"Could you please restart the index service?", reply, "question"},
		{"Can you let me run the tests?", reply, "question"},
		{"Anything else about the index?", reply, "question"},
		{"Any other questions about the index?", reply, "question"},
	} {
		if got := FilterReason(tc.text, tc.reply); got != tc.want {
			t.Errorf("FilterReason(%q, %q) = %q, want %q", tc.text, tc.reply, got, tc.want)
		}
	}
}

func TestUnconfirmedAction(t *testing.T) {
	const (
		approval = "线上变更仍需你单独授权，是否授权本次部署？"
		deferred = "只清理了本机，备份暂时不动。"
		check    = "请打开新客户端试试，确认可用后再停用旧版本。"
	)
	for _, tc := range []struct{ text, reply, want string }{
		{"同意执行变更，失败就回退", approval, "implied_approval"},
		{"我已批准，线上直接部署", approval, "implied_approval"},
		{"授权你发布", approval, "implied_approval"},
		{"执行吧", approval, "implied_approval"},
		{"可以", approval, "implied_approval"},
		{"同意执行变更", "", "implied_approval"},
		{"执行吧", "请明确授权本次部署。", "implied_approval"},
		{"我已批准，线上直接部署", "请授权本次部署。", "implied_approval"},
		{"同意", "本次生产部署仍需明确授权，请回复同意或拒绝。", "implied_approval"},
		{"部署吧", "本次生产部署仍需明确授权，回复部署吧即可执行。", "implied_approval"},
		{"可以", "生产部署仍需授权。", "implied_approval"},
		{"继续", "生产部署不需要授权。下一步补文档。", ""},
		{"部署吧", "本次生产部署需要你同意。", "implied_approval"},
		{"可以", "部署前需要你同意。", "implied_approval"},
		{"部署吧", "需要你同意后我再部署。", "implied_approval"},
		{"继续", "这个接口需要授权，已接好 token。下一步补测试？", ""},
		{"可以", "生产部署等你授权。", "implied_approval"},
		{"部署吧", "等你批准后我再部署。", "implied_approval"},
		{"继续", "线上发布需你授权后执行。", "implied_approval"},
		{"部署吧", "请批准后我再部署。", "implied_approval"},
		{"继续", "不需要你授权。剩余的是文字整理。", ""},
		{"同意部署前端", approval, "implied_approval"},
		{"授权本次部署", approval, "implied_approval"},
		{"同意本次部署", approval, "implied_approval"},
		{"可以部署", approval, "implied_approval"},
		{"确认部署", approval, "implied_approval"},
		{"好，执行吧", approval, "implied_approval"},
		{"可以，执行吧", approval, "implied_approval"},
		{"继续", "本次改动无需你授权，下一步补文档，要继续吗？", ""},
		{"继续", "接口需要 OAuth 授权，已接好。", ""},
		{"没问题", "检查完日志后已修复。要合并吗？", ""},
		{"授权执行后会有什么影响？", approval, ""},
		{"不同意执行，先查明原因", approval, ""},
		{"好，先做只读验证，别执行", approval, ""},
		{"执行之前确认一下影响范围", approval, ""},
		{"等通过后再合并，线上另外授权", approval, ""},
		{"授权执行前要检查哪些条件？", approval, ""},
		{"可以", "需要解释细节吗？", ""},
		{"备份也一起删掉", deferred, "scope_expansion"},
		{"暂时不动，发布后再同步删除备份", deferred, "scope_expansion"},
		{"顺便把备份删掉", deferred, "scope_expansion"},
		{"备份也不用删", deferred, ""},
		{"备份也无需删除", deferred, ""},
		{"顺便看下测试覆盖率", deferred, ""},
		{"同时确认删除接口的返回值", deferred, ""},
		{"备份也不用删了", deferred, ""},
		{"备份顺手删掉", deferred, "scope_expansion"},
		{"不用的备份也删掉", deferred, "scope_expansion"},
		{"无用的 import 也删掉", "其他文件未修改", ""},
		{"不允许把备份也删除", deferred, ""},
		{"不要把备份也删了", deferred, ""},
		{"备份也删除会有什么影响？", deferred, ""},
		{"也一起删掉旧缓存", "任务完成。", ""},
		{"测了，可以了", check, "unverified_result"},
		{"已经试过了，没问题", check, "unverified_result"},
		{"客户端可用，停用旧版本", check, "unverified_result"},
		{"客户端可用，停用旧版本", "请你验证新客户端是否可用，再停用旧版本。", "unverified_result"},
		{"新客户端正常，停用旧版本", "请验证新客户端后再停用旧版本。", "unverified_result"},
		{"登录正常", "请你验证登录是否正常。", "unverified_result"},
		{"没问题", "确认根因后已修复。要合并吗？", ""},
		{"登录正常", "请确认登录是否正常。", "unverified_result"},
		{"客户端可用，停用旧版本", "请你确认新客户端是否可用，再停用旧版本。", "unverified_result"},
		{"新客户端可用，停用旧版本", "请确认新客户端是否可用，再停用旧版本。", "unverified_result"},
		{"没问题", "请确认是否合并。", ""},
		{"客户端 v2.1 正常，停用旧版本", check, "unverified_result"},
		{"试过了，停用旧版本后就不正常了", check, ""},
		{"验证过了，停用旧版本", check, "unverified_result"},
		{"试过了，停用旧版本吧", check, "unverified_result"},
		{"客户端正常，旧版还没停，直接停用", check, "unverified_result"},
		{"测了，不太正常", check, ""},
		{"客户端没有恢复正常", check, ""},
		{"确认客户端正常，再停用旧版本", check, ""},
		{"确认客户端正常后再关闭旧版本", check, ""},
		{"如果客户端可用，再关旧版本", check, ""},
		{"新客户端不可用，继续用旧的", check, ""},
		{"客户端可用，停用旧版本", "客户端已验证，可以使用。", ""},
	} {
		if got := FilterReason(tc.text, tc.reply); got != tc.want {
			t.Errorf("FilterReason(%q, %q) = %q, want %q", tc.text, tc.reply, got, tc.want)
		}
	}
}
