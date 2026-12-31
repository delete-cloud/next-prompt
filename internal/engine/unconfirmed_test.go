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
		{"Also delete the backups", "backups 暂时不动。", "scope_expansion"},
		{"Can you also delete the backups", deferred, "scope_expansion"},
		{"Delete the backups, not the logs", deferred, "scope_expansion"},
		{"Also remove the “backups”", "I kept the “backups” for now.", "scope_expansion"},
		{"Delete the backups too", "The backups were left intact.", "scope_expansion"},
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
