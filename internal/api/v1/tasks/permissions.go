package tasks

// What each route asks for. An access system that names these otherwise changes this file alone.
const (
	resource     = "tasks"
	actionView   = "view"
	actionManage = "manage"
	// Changes and tools have permissions of their own, which their own API asks for too.
	toolResource = "tool"
	toolUse      = "use"
	toolApprove  = "approve"
)
