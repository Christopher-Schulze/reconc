package hooks

// OutdatedKinds lists the hosts connected to a repository whose managed files
// are not the ones this Reconc writes and can be installed again without
// overwriting anything foreign. A user-global integration is not part of a
// repository.
func OutdatedKinds(repoRoot string) ([]string, error) {
	reports, err := InspectPlatforms(repoRoot)
	if err != nil {
		return nil, err
	}
	kinds := []string{}
	for _, report := range reports {
		if report.Kind != KindKimiCode && report.renewable() {
			kinds = append(kinds, report.Kind)
		}
	}
	return kinds, nil
}

// Outdated reports a hook that runs but is not the one this Reconc writes.
func (report PlatformStatus) Outdated() bool {
	return report.outdated && report.Executable && report.renewable()
}

func (report PlatformStatus) renewable() bool {
	return report.Installed && report.State == StateDegraded &&
		(report.remediation.Disposition == remediationInstall || report.remediation.Disposition == remediationForceRepair)
}
