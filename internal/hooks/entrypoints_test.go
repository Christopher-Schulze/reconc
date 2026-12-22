package hooks

// PrimaryNativeEvent derives the advertised host event from the first
// non-compatibility binding.
func (capability Capability) PrimaryNativeEvent() string {
	for _, binding := range capability.Bindings {
		if !binding.Compatibility {
			return binding.NativeEvent
		}
	}
	return ""
}

// VerificationSurfaceFor resolves one exact shared matrix entry.
func VerificationSurfaceFor(kind, surface string) (VerificationSurface, bool) {
	for _, candidate := range VerificationSurfaces() {
		if candidate.Kind == kind && candidate.Surface == surface {
			return candidate, true
		}
	}
	return VerificationSurface{}, false
}
