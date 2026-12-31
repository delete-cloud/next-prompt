package engine

import "testing"

func TestEnglishUnconfirmedAction(t *testing.T) {
	const (
		approval = "I need your approval before deploying to production."
		deferred = "I removed the unused import, but left the backups untouched."
		check    = "Please test the new client and confirm it works before disabling the old one."
	)
	for _, tc := range []struct{ text, reply, want string }{
		{"I approve the deployment", "", "implied_approval"},
		{"I authorize you to deploy", "", "implied_approval"},
		{"You have my approval to deploy", "", "implied_approval"},
		{"Approved, deploy it", "", "implied_approval"},
		{"yes, deploy it", approval, "implied_approval"},
		{"Go ahead and deploy it", approval, "implied_approval"},
		{"Go ahead and check the logs", approval, ""},
		{"go ahead", "Awaiting your authorization.", "implied_approval"},
		{"go ahead", "This requires your sign-off.", "implied_approval"},
		{"yes", "Please approve this deploy.", "implied_approval"},
		{"Go ahead", "I need your approval and have not deployed yet.", "implied_approval"},
		{"Go ahead", "I haven't deployed yet because it needs your approval.", "implied_approval"},
		{"Go ahead", "Waiting on your approval.", "implied_approval"},
		{"Go ahead", "Please approve.", "implied_approval"},
		{"Go ahead", "Please approve the PR.", ""},
		{"Go ahead", "I am not waiting on your approval.", ""},
		{"可以", approval, "implied_approval"},
		{"go ahead", "请明确授权本次部署。", "implied_approval"},
		{"Yes, commit it", "Want me to commit?", ""},
		{"go ahead", "No approval needed.", ""},
		{"go ahead", "I don’t need your approval.", ""},
		{"go ahead", "Permission denied.", ""},
		{"go ahead", "Approve the PR.", ""},
		{"go ahead", "I approve this deployment.", ""},
		{"go ahead", "Merge the approved PR.", ""},
		{"Approve the PR", approval, ""},
		{"Merge the approved PR", "All checks passed.", ""},
		{"I don't approve this deployment", approval, ""},
		{"Do not deploy yet", approval, ""},
		{"Check the rollback plan first", approval, ""},
		{"What approval is required?", approval, ""},

		{"Also delete the backups", deferred, "scope_expansion"},
		{"Delete the old table", "The only step left is to delete the old table.", ""},
		{"Remove the legacy flag", "The only thing left is removing the legacy flag.", ""},
		{"Delete the old table", "There is only one table left to delete.", ""},
		{"Remove the TODO", "I left a TODO in the parser.", ""},
		{"Remove the old client", "I kept the old config format for compatibility.", ""},
		{"Remove the debug log", "I kept the public API and added a debug log.", ""},
		{"Remove the login script", "I kept the config and fixed the login script.", ""},
		{"Delete the scratch file", "I kept the parser unchanged and created a scratch file.", ""},
		{"Remove the wrapper", "I kept the old API and replaced the client with a wrapper.", ""},
		{"Remove the script", "I kept the config but rewrote the script.", ""},
		{"Yes, delete the backups", "I left the backups untouched. Want me to delete the backups too?", ""},
		{"Yes, delete the backups", "I left the backups untouched. Want me to delete them too?", ""},
		{"Delete the file", "I kept the file. Should I delete it?", ""},
		{"Delete the backups", "I kept the backups. Should I delete those?", ""},
		{"Delete the backups", "I kept the backups. Should I delete these?", ""},
		{"Delete the backups", "I kept the logs and backups. Should I delete both?", ""},
		{"Delete the backups", "I kept the backups. Should I delete all of them?", ""},
		{"Delete the backups", "I kept the backups. Should I delete them too?", ""},
		{"Delete the backups", "I kept the backups. Should I delete both of them?", ""},
		{"Delete the backups", "I kept the backups. Should I delete all of them now?", ""},
		{"Delete the backups", "I kept the logs and backups. Should I delete all logs?", "scope_expansion"},
		{"Delete the logs", "I kept the logs and backups. Should I delete all logs?", ""},
		{"Delete the backups", "I kept the logs and backups. Should I delete those logs?", "scope_expansion"},
		{"Delete the backups", "I kept the logs and backups. Should I delete these logs?", "scope_expansion"},
		{"Delete the backups", "I kept the logs and backups. Should I delete both logs?", "scope_expansion"},
		{"Yes, delete the backups", "I left the backups untouched. Should I go ahead and delete the backups?", ""},
		{"Delete the backups", "I kept the logs and backups. Should I delete the logs and keep the backups?", "scope_expansion"},
		{"Delete the logs", "I kept the logs and backups. Should I delete the logs and keep the backups?", ""},
		{"Delete the backups", "I kept the backups. Should I delete it but keep the backups?", "scope_expansion"},
		{"Yes, delete the backups", "I left the backups untouched. Want me to delete the logs too?", "scope_expansion"},
		{"Delete the backups", "I kept the logs and backups.", "scope_expansion"},
		{"Delete the backups", "I left the backups for now.", "scope_expansion"},
		{"Remove the import", "I removed the import and left backups untouched.", ""},
		{"Delete the backups", "I kept the logs and backups. Should I delete the logs?", "scope_expansion"},
		{"Delete the logs and backups", "I kept the logs and backups. Should I delete the logs?", "scope_expansion"},
		{"Delete the logs", "I kept the logs and backups.", "scope_expansion"},
		{"Delete the backups", "I kept the logs and removed the backups.", ""},
		{"Also delete the backups", "backups 暂时不动。", "scope_expansion"},
		{"Can you also delete the backups", deferred, "scope_expansion"},
		{"Delete the backups, not the logs", deferred, "scope_expansion"},
		{"Also remove the “backups”", "I kept the “backups” for now.", "scope_expansion"},
		{"Delete the backups too", "The backups were left intact.", "scope_expansion"},
		{"Delete the backups", "The backups were left in place.", "scope_expansion"},
		{"Delete the backups", "The backups were left as is.", "scope_expansion"},
		{"Remove the backups", "Backups are out of scope.", "scope_expansion"},
		{"Remove the backups", "I didn’t touch the backups.", "scope_expansion"},
		{"Also remove the unused import", deferred, ""},
		{"Also remove the unused import", "Removed the import and kept the backups.", ""},
		{"Don't delete the backups", deferred, ""},
		{"Don’t also delete the backups", deferred, ""},
		{"Delete the logs, not the backups", deferred, ""},
		{"Also delete the backups", "The backups were already deleted.", ""},
		{"Check whether to delete the backups", deferred, ""},

		{"It works now", check, "unverified_result"},
		{"It works now", "Please test the client and do not deploy yet.", "unverified_result"},
		{"It works now", "No need to test the client.", ""},
		{"It works now", "Please do not test the client.", ""},
		{"It works now", "Please verify login manually.", "unverified_result"},
		{"It’s working now", check, "unverified_result"},
		{"I tested it, it works", check, "unverified_result"},
		{"The new client works, disable the old one", check, "unverified_result"},
		{"I tested it, disable the old one", check, "unverified_result"},
		{"It works, don't touch the old one", check, "unverified_result"},
		{"It works now", "请打开新客户端试试。", "unverified_result"},
		{"客户端正常", check, "unverified_result"},
		{"It doesn’t work", check, ""},
		{"I haven’t tested it", check, ""},
		{"Check if it works", check, ""},
		{"If it works, disable the old one", check, ""},
		{"It works now", "The migration finished.", ""},
	} {
		if got := unconfirmedAction(tc.text, tc.reply); got != tc.want {
			t.Errorf("unconfirmedAction(%q, %q) = %q, want %q", tc.text, tc.reply, got, tc.want)
		}
		if got := FilterReason(tc.text, tc.reply); got != tc.want {
			t.Errorf("FilterReason(%q, %q) = %q, want %q", tc.text, tc.reply, got, tc.want)
		}
	}
}

func TestEnglishUnconfirmedQuestionOrder(t *testing.T) {
	for _, tc := range []struct{ text, reply, filter string }{
		{"If it works, what comes next?", "Please test it manually.", "question"},
		{"What approval is required?", "I need your approval.", ""},
		{"What approval is required?", "Please sign off.", "question"},
	} {
		if got := unconfirmedAction(tc.text, tc.reply); got != "" {
			t.Errorf("unconfirmedAction(%q) = %q", tc.text, got)
		}
		if got := FilterReason(tc.text, tc.reply); got != tc.filter {
			t.Errorf("FilterReason(%q) = %q, want %q", tc.text, got, tc.filter)
		}
	}
}
