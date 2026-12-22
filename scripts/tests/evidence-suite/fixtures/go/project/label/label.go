// Package label formats names.
package label

// Short returns the first three characters of name.
func Short(name string) string {
	return name[:3]
}
