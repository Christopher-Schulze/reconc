package actionevidence

import "slices"

// DecodeReport reads a rendered report back under the same strict rules as
// every other evidence document.
func DecodeReport(body []byte) (Report, error) {
	var report Report
	if err := decodeStrictObject(body, &report); err != nil {
		return Report{}, err
	}
	return report, ValidateReport(report)
}

func AllFactIDs() []FactID {
	return slices.Clone(allFactIDs[:])
}
