package harnesspack

func LoadArchive(body []byte, productVersion string) (*Pack, error) {
	return loadArchive(body, productVersion, false)
}
