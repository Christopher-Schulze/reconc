package usercli

func LoadReceipt() (*Receipt, string, error) {
	paths, err := resolveReceiptPaths()
	if err != nil {
		return nil, "", err
	}
	receipt, err := loadReceiptFile(paths.receipt)
	return receipt, paths.receipt, err
}

func WriteReceipt(receipt *Receipt) (bool, string, error) {
	paths, err := resolveReceiptPaths()
	if err != nil {
		return false, "", err
	}
	var changed bool
	err = withReceiptLock(paths, func() error {
		var writeErr error
		changed, writeErr = writeReceiptUnlocked(paths.receipt, receipt)
		return writeErr
	})
	return changed, paths.receipt, err
}

func InstallCurrent(installDir string) (*InstallReport, error) {
	return installCurrent(installDir, InstallOptions{}, false)
}
