package desktop

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func hideConsole(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// systemPath повертає шлях, який прочитає PostgreSQL: він розуміє лише літери мови Windows.
// Тому «C:\Users\Ігор» замінюється коротким системним іменем на зразок C:\Users\1F2A~1.
func systemPath(path string) string {
	if isPlain(path) {
		return path
	}
	long, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	short := make([]uint16, windows.MAX_LONG_PATH)
	if _, err = windows.GetShortPathName(long, &short[0], uint32(len(short))); err == nil {
		return windows.UTF16ToString(short)
	}
	// Ще не створений файл короткого імені не має, але його має тека.
	if dir := filepath.Dir(path); dir != path {
		return filepath.Join(systemPath(dir), filepath.Base(path))
	}
	return path
}

// readablePath каже, що робити, коли в шляху є літери не мови Windows, наприклад кирилиця
// в англійській Windows, а короткого імені немає: PostgreSQL отримав би замість них «?».
func readablePath(paths ...string) error {
	for _, path := range paths {
		if text, err := windows.UTF16FromString(systemPath(path)); err != nil || !fitsSystemLanguage(text) {
			return fmt.Errorf("база даних не може прочитати шлях «%s». Візьміть портативну версію програми й розпакуйте її в теку з латинською назвою, наприклад C:\\SEO", path)
		}
	}
	return nil
}

var wideCharToMultiByte = windows.NewLazySystemDLL("kernel32.dll").NewProc("WideCharToMultiByte")

func fitsSystemLanguage(text []uint16) bool {
	const systemLanguage, noBestFit = 0, 0x400 // CP_ACP, WC_NO_BEST_FIT_CHARS
	var replaced int32
	size, _, _ := wideCharToMultiByte.Call(systemLanguage, noBestFit, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)), 0, 0, 0, uintptr(unsafe.Pointer(&replaced)))
	// Коли мова Windows — UTF-8, перевірка недоступна й не потрібна.
	return size == 0 || replaced == 0
}

// plainFolders — теки, шлях до яких не залежить від імені користувача.
func plainFolders() []string {
	return []string{os.Getenv("ProgramData"), os.Getenv("PUBLIC"), os.TempDir()}
}

// programJob закривається разом із програмою, навіть якщо вона завершилася аварійно.
var programJob = sync.OnceValues(func() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	return job, err
})

func endWithProgram(process *os.Process) error {
	job, err := programJob()
	if err != nil {
		return err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(process.Pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.AssignProcessToJobObject(job, handle)
}

// protect лишає доступ до теки даних користувачу, системі й адміністраторам, як private-files.ps1.
func protect(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	var entries []windows.EXPLICIT_ACCESS
	for _, sid := range []*windows.SID{user.User.Sid, system, administrators} {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// lockFile тримає файл відкритим без спільного доступу: система відпустить його разом із програмою.
func lockFile(name string) (func(), error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, errRunning
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = windows.CloseHandle(handle) }, nil
}

func findBrowser() string {
	if path := os.Getenv("SEO_AUDITOR_BROWSER"); path != "" {
		return path
	}
	for _, name := range []string{"chrome.exe", "msedge.exe"} {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			key, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+name, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			path, _, err := key.GetStringValue("")
			_ = key.Close()
			path = strings.Trim(path, `"`)
			if _, missing := os.Stat(path); err == nil && missing == nil {
				return path
			}
		}
	}
	return ""
}

var setThreadExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

// postponeSleep відлічує час до сну спочатку, ніби користувач щойно торкнувся миші.
func postponeSleep() { _, _, _ = setThreadExecutionState.Call(1) } // ES_SYSTEM_REQUIRED

// windowClass — ім'я, за яким другий запуск знаходить вікно програми з тією самою текою даних.
func windowClass(dir string) string {
	return fmt.Sprintf("SEOAuditor-%x", sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dir)))))[:24]
}

func send(dir string, kind uintptr) bool {
	class, _ := windows.UTF16PtrFromString(windowClass(dir))
	handle, _, _ := findWindow.Call(uintptr(unsafe.Pointer(class)), 0)
	if handle == 0 {
		return false
	}
	// Вивести вікно наперед може лише процес, який щойно запустив користувач: він ділиться цим правом.
	var owner uint32
	if _, err := windows.GetWindowThreadProcessId(windows.HWND(handle), &owner); err == nil {
		_, _, _ = allowSetForegroundWindow.Call(uintptr(owner))
	}
	posted, _, _ := postMessage.Call(handle, kind, 0, 0)
	return posted != 0
}

func showRunning(dir string) bool { return send(dir, wmShowAgain) }

func askToClose(dir string) bool { return send(dir, wmClose) }
