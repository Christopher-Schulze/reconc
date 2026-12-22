package hooks

// cursorDocumentedSurfaces names the Cursor surfaces that document one event.
func cursorDocumentedSurfaces(nativeEvent string) []HostSurface {
	if nativeEvent == "afterTabFileEdit" {
		return []HostSurface{HostSurfaceCursorTab}
	}
	surfaces := []HostSurface{
		HostSurfaceCursorDesktopAgent,
		HostSurfaceCursorDesktopCmdK,
	}
	switch nativeEvent {
	case "sessionStart", "sessionEnd", "preToolUse", "postToolUse", "postToolUseFailure",
		"beforeShellExecution", "afterShellExecution", "afterFileEdit", "beforeSubmitPrompt", "stop":
		surfaces = append(surfaces,
			HostSurfaceCursorCLIInteractive,
			HostSurfaceCursorCLIPrint,
		)
	case "beforeMCPExecution", "afterMCPExecution":
		surfaces = append(surfaces, HostSurfaceCursorCLIPrint)
	case "workspaceOpen":
		return append(surfaces,
			HostSurfaceCursorCLIInteractive,
			HostSurfaceCursorCLIPrint,
		)
	}
	switch nativeEvent {
	case "sessionStart", "sessionEnd", "beforeMCPExecution", "afterMCPExecution", "workspaceOpen":
		return surfaces
	default:
		return append(surfaces, HostSurfaceCursorCloud)
	}
}
