package hooks

import "testing"

func TestAdviceIsOneCommandThatWorks(t *testing.T) {
	for _, test := range []struct {
		plan remediationPlan
		want string
	}{
		{hookInstallRemediation(KindKimiCode, "", false), "run `reconc hook install kimi-code`"},
		{hookInstallRemediation(KindClaudeCode, "/some/where", true), "run `reconc hook install claude-code . --force`"},
		{manualRemediation("Remove that setting."), "Remove that setting."},
		{hostRemediation("Start Pi, or once:", remediationCommand{Program: "pi", Args: []string{"--approve"}}), "Start Pi, or once: `pi --approve`"},
		{noRemediation(), ""},
	} {
		if got := (PlatformStatus{remediation: test.plan}).Advice(); got != test.want {
			t.Errorf("advice %q, want %q", got, test.want)
		}
	}
}

func TestInPlaceLeavesTheHostToItsUser(t *testing.T) {
	install, host := hookInstallRemediation(KindPi, "/a", false), hostRemediation("Approve it.", remediationCommand{})
	for _, test := range []struct {
		state            ActivationState
		plan             remediationPlan
		inPlace, skipped bool
	}{
		{StateConfigured, noRemediation(), true, false},
		{StateConfigured, host, true, true},
		{StateInstalled, host, true, true},
		{StateInstalled, noRemediation(), true, true},
		{StateInstalled, install, false, false},
		{StateDegraded, host, false, false},
		{StateAbsent, install, false, false},
	} {
		report := PlatformStatus{State: test.state, remediation: test.plan}
		if report.InPlace() != test.inPlace || report.Skipped() != test.skipped {
			t.Errorf("%s with %s: in place %t, skipped %t", test.state, test.plan.Disposition, report.InPlace(), report.Skipped())
		}
	}
}
