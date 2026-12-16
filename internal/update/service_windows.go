package update

import "golang.org/x/sys/windows/svc"

// DetectService is a restart hint when this process runs under the Windows
// service manager, else "".
func DetectService() string {
	if ok, err := svc.IsWindowsService(); err == nil && ok {
		return "restart the knoll service (services.msc)"
	}
	return ""
}

// DetectServiceRestart is the zero value: the user restarts a Windows service.
func DetectServiceRestart() ServiceRestart { return ServiceRestart{} }
