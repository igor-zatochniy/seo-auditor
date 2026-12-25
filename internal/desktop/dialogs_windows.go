package desktop

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	taskDialogIndirect = windows.NewLazySystemDLL("comctl32.dll").NewProc("TaskDialogIndirect")
	getSaveFileName    = windows.NewLazySystemDLL("comdlg32.dll").NewProc("GetSaveFileNameW")
)

func message(owner uintptr, text string, flags uint32) int32 {
	body, err := windows.UTF16PtrFromString(strings.ReplaceAll(text, "\x00", ""))
	if err != nil {
		return 0
	}
	title, _ := windows.UTF16PtrFromString(programTitle)
	answer, _ := windows.MessageBox(windows.HWND(owner), body, title, flags|windows.MB_SETFOREGROUND)
	return answer
}

func showError(text string) { message(0, text, windows.MB_ICONERROR) }

// choose показує запитання з великими кнопками-діями: дія в першому рядку, пояснення в другому.
// Звичайні «Так» і «Ні» Windows пише мовою системи, а не програми. Повертає номер кнопки або -1.
func choose(owner uintptr, question string, actions ...string) int {
	if taskDialogIndirect.Find() != nil {
		// Без маніфесту (наприклад, після go run) великих кнопок немає: лишаємо все як є.
		return -1
	}
	keep := make([]*uint16, 0, len(actions)+2)
	pointer := func(text string) uint64 {
		p, _ := windows.UTF16PtrFromString(text)
		keep = append(keep, p)
		return uint64(uintptr(unsafe.Pointer(p)))
	}
	const firstButton = 100
	// Структури TASKDIALOG_BUTTON і TASKDIALOGCONFIG у Windows не мають вирівнювання полів.
	buttons := make([]byte, 12*len(actions))
	for i, action := range actions {
		binary.LittleEndian.PutUint32(buttons[12*i:], uint32(firstButton+i))
		binary.LittleEndian.PutUint64(buttons[12*i+4:], pointer(action))
	}
	config := make([]byte, 160)
	binary.LittleEndian.PutUint32(config, uint32(len(config)))
	binary.LittleEndian.PutUint64(config[4:], uint64(owner))
	binary.LittleEndian.PutUint32(config[20:], 0x8|0x10|0x1000) // можна закрити, великі кнопки, посередині вікна
	binary.LittleEndian.PutUint64(config[28:], pointer(programTitle))
	binary.LittleEndian.PutUint64(config[44:], pointer(question))
	binary.LittleEndian.PutUint32(config[60:], uint32(len(actions)))
	binary.LittleEndian.PutUint64(config[64:], uint64(uintptr(unsafe.Pointer(&buttons[0]))))
	binary.LittleEndian.PutUint32(config[72:], firstButton)
	var pressed int32
	result, _, _ := taskDialogIndirect.Call(uintptr(unsafe.Pointer(&config[0])), uintptr(unsafe.Pointer(&pressed)), 0, 0)
	runtime.KeepAlive(keep)
	runtime.KeepAlive(buttons)
	if index := int(pressed) - firstButton; result == 0 && index >= 0 && index < len(actions) {
		return index
	}
	return -1
}

type saveFileOptions struct {
	Size                          uint32
	Owner, Instance               uintptr
	Filter, CustomFilter          *uint16
	CustomFilterSize, FilterIndex uint32
	File                          *uint16
	FileSize                      uint32
	FileTitle                     *uint16
	FileTitleSize                 uint32
	InitialDir, Title             *uint16
	Flags                         uint32
	FileOffset, ExtensionOffset   uint16
	DefaultExtension              *uint16
	CustomData, Hook              uintptr
	TemplateName                  *uint16
	Reserved                      uintptr
	ReservedSize, FlagsEx         uint32
}

// askWhereToSave показує вікно «Зберегти як». Порожній рядок — користувач передумав.
func askWhereToSave(owner uintptr, folder, name string) string {
	if folder == "" {
		folder, _ = windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	}
	extension := strings.TrimPrefix(filepath.Ext(name), ".")
	path := make([]uint16, windows.MAX_LONG_PATH)
	suggested, err := windows.UTF16FromString(name)
	if err != nil {
		return ""
	}
	copy(path, suggested)
	directory, _ := windows.UTF16PtrFromString(folder)
	suffix, _ := windows.UTF16PtrFromString(extension)
	filter := filterFor(extension)
	options := saveFileOptions{Owner: owner, Filter: &filter[0], FilterIndex: 1, File: &path[0], FileSize: uint32(len(path)), InitialDir: directory, DefaultExtension: suffix,
		Flags: 0x2 | 0x4 | 0x8 | 0x800 | 0x80000} // запитати про заміну, не міняти поточну теку, лише наявна тека
	options.Size = uint32(unsafe.Sizeof(options))
	if chosen, _, _ := getSaveFileName.Call(uintptr(unsafe.Pointer(&options))); chosen == 0 {
		return ""
	}
	return windows.UTF16ToString(path)
}

// filterFor складає список типів для вікна збереження: пари рядків і порожній рядок у кінці.
func filterFor(extension string) []uint16 {
	names := map[string]string{"html": "Вебсторінка", "csv": "Таблиця CSV", "json": "Файл JSON", "md": "Текст Markdown"}
	var filter []uint16
	add := func(text string) {
		encoded, _ := windows.UTF16FromString(text) // із нулем у кінці
		filter = append(filter, encoded...)
	}
	if name := names[extension]; name != "" {
		add(name + " (*." + extension + ")")
		add("*." + extension)
	}
	add("Усі файли (*.*)")
	add("*.*")
	return append(filter, 0)
}

// openFile відкриває файл або адресу програмою, яку для них вибрав користувач.
func openFile(target string) { shellExecute(target, "") }

// revealFile показує збережений файл у його теці.
func revealFile(path string) { shellExecute("explorer.exe", `/select,"`+path+`"`) }

func shellExecute(target, arguments string) {
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return
	}
	var parameters *uint16
	if arguments != "" {
		parameters, _ = windows.UTF16PtrFromString(arguments)
	}
	verb, _ := windows.UTF16PtrFromString("open")
	_ = windows.ShellExecute(0, verb, file, parameters, nil, windows.SW_SHOWNORMAL)
}
