package desktop

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var (
	user32                   = windows.NewLazySystemDLL("user32.dll")
	allowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")
	createWindowEx           = user32.NewProc("CreateWindowExW")
	defWindowProc            = user32.NewProc("DefWindowProcW")
	destroyWindow            = user32.NewProc("DestroyWindow")
	dispatchMessage          = user32.NewProc("DispatchMessageW")
	findWindow               = user32.NewProc("FindWindowW")
	getDpiForWindow          = user32.NewProc("GetDpiForWindow")
	getMessage               = user32.NewProc("GetMessageW")
	getSystemMetrics         = user32.NewProc("GetSystemMetrics")
	getWindowPlacement       = user32.NewProc("GetWindowPlacement")
	isIconic                 = user32.NewProc("IsIconic")
	loadCursor               = user32.NewProc("LoadCursorW")
	loadImage                = user32.NewProc("LoadImageW")
	postMessage              = user32.NewProc("PostMessageW")
	postQuitMessage          = user32.NewProc("PostQuitMessage")
	registerClassEx          = user32.NewProc("RegisterClassExW")
	setForegroundWindow      = user32.NewProc("SetForegroundWindow")
	setTimer                 = user32.NewProc("SetTimer")
	setWindowPlacement       = user32.NewProc("SetWindowPlacement")
	setWindowPos             = user32.NewProc("SetWindowPos")
	showWindow               = user32.NewProc("ShowWindow")
	systemParametersInfo     = user32.NewProc("SystemParametersInfoW")
	translateMessage         = user32.NewProc("TranslateMessage")
	createSolidBrush         = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateSolidBrush")
)

const (
	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmSetFocus      = 0x0007
	wmClose         = 0x0010
	wmEndSession    = 0x0016
	wmGetMinMaxInfo = 0x0024
	wmTimer         = 0x0113
	wmDPIChanged    = 0x02E0
	wmShowAgain     = 0x8001 // власне повідомлення: другий запуск просить показати вікно

	wsOverlappedWindow = 0x00CF0000
	cwUseDefault       = 0x80000000
	swShowMaximized    = 3
	swShow             = 5
	swRestore          = 9
	idYes              = 6

	minWidth, minHeight         = 960, 620
	defaultWidth, defaultHeight = 1320, 880
	tickMilliseconds            = 250
	ticksPerAuditCheck          = 12 // раз на три секунди
)

type rectangle struct{ Left, Top, Right, Bottom int32 }

type windowPlacement struct {
	Length, Flags, Show uint32
	Minimized           [2]int32
	Maximized           [2]int32
	Normal              rectangle
}

type windowClassEx struct {
	Size, Style             uint32
	Procedure               uintptr
	ClassExtra, WindowExtra int32
	Instance, Icon, Cursor  uintptr
	Background              uintptr
	MenuName, ClassName     *uint16
	SmallIcon               uintptr
}

type windowMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          [2]int32
}

//go:embed window.js
var pageScript string

// window — рамка Windows, у якій WebView2 показує сторінки застосунку. Усі методи працюють у
// потоці, який створив вікно.
type window struct {
	program  *program
	handle   uintptr
	view     *edge.Chromium
	embedded bool // WebView2 уже у вікні
	closing  bool // вікно намагалися закрити, доки воно створювалося
	hidden   bool // вікно закрито, але аудит ще триває
	ticks    int
	failure  error
	tasks    chan func() // те, що інші потоки просять зробити в потоці вікна
	saved    string      // останній збережений файл
}

// theWindow потрібне віконній процедурі: Windows викликає її без контексту.
var theWindow *window

func (p *program) showWindow() error {
	if version, err := webviewloader.GetAvailableCoreWebView2BrowserVersionString(""); err != nil || version == "" {
		slog.Warn("WebView2 не встановлено: програма відкриється у браузері", "error", err)
		return p.showInBrowser()
	}
	w := &window{program: p, tasks: make(chan func(), 16)}
	theWindow = w
	if err := w.create(); err != nil {
		slog.Error("Не вдалося створити вікно: програма відкриється у браузері", "error", err)
		return p.showInBrowser()
	}
	w.embed()
	for {
		var m windowMessage
		if more, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(more) <= 0 {
			return w.failure
		}
		_, _, _ = translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (w *window) create() error {
	var instance windows.Handle
	if err := windows.GetModuleHandleEx(0, nil, &instance); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(windowClass(w.program.home.Dir))
	if err != nil {
		return err
	}
	title, _ := windows.UTF16PtrFromString(programTitle)
	icon := func(metric uintptr) uintptr {
		size, _, _ := getSystemMetrics.Call(metric)
		handle, _, _ := loadImage.Call(uintptr(instance), 1, 1, size, size, 0) // перша іконка програми, IMAGE_ICON
		return handle
	}
	cursor, _, _ := loadCursor.Call(0, 32512)             // IDC_ARROW
	background, _, _ := createSolidBrush.Call(0x00201B1C) // #1c1b20, як у застосунку
	class := windowClassEx{Procedure: windows.NewCallback(windowProcedure), Instance: uintptr(instance), Icon: icon(11), SmallIcon: icon(49),
		Cursor: cursor, Background: background, ClassName: name}
	class.Size = uint32(unsafe.Sizeof(class))
	if atom, _, err := registerClassEx.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
		return err
	}
	handle, _, err := createWindowEx.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)), wsOverlappedWindow,
		cwUseDefault, cwUseDefault, cwUseDefault, cwUseDefault, 0, 0, uintptr(instance), 0)
	if handle == 0 {
		return err
	}
	w.handle = handle
	w.place()
	_, _, _ = setForegroundWindow.Call(handle)
	_, _, _ = setTimer.Call(handle, 1, tickMilliseconds, 0)
	return nil
}

func (w *window) scale(pixels int32) int32 {
	dpi, _, _ := getDpiForWindow.Call(w.handle)
	return pixels * int32(max(dpi, 96)) / 96
}

// place повертає вікно туди, де його лишили. Windows сама поверне на екран вікно, яке опинилося
// поза ним, наприклад після від'єднання монітора.
func (w *window) place() {
	placement := windowPlacement{Show: windows.SW_SHOWNORMAL}
	if saved := w.program.home.Settings.Window; saved != nil {
		placement.Normal = rectangle{saved.Left, saved.Top, saved.Right, saved.Bottom}
		if saved.Maximized {
			placement.Show = swShowMaximized
		}
	} else {
		var area rectangle
		_, _, _ = systemParametersInfo.Call(0x30, 0, uintptr(unsafe.Pointer(&area)), 0) // SPI_GETWORKAREA
		width, height := min(w.scale(defaultWidth), (area.Right-area.Left)*95/100), min(w.scale(defaultHeight), (area.Bottom-area.Top)*95/100)
		left, top := (area.Right-area.Left-width)/2, (area.Bottom-area.Top-height)/2
		placement.Normal = rectangle{left, top, left + width, top + height}
	}
	placement.Length = uint32(unsafe.Sizeof(placement))
	_, _, _ = setWindowPlacement.Call(w.handle, uintptr(unsafe.Pointer(&placement)))
}

func (w *window) remember() {
	placement := windowPlacement{}
	placement.Length = uint32(unsafe.Sizeof(placement))
	if ok, _, _ := getWindowPlacement.Call(w.handle, uintptr(unsafe.Pointer(&placement))); ok != 0 {
		w.program.home.Settings.Window = &Placement{placement.Normal.Left, placement.Normal.Top, placement.Normal.Right, placement.Normal.Bottom,
			placement.Show == swShowMaximized}
	}
}

func (w *window) embed() {
	w.view = edge.NewChromium()
	w.view.DataPath = w.program.home.path("window")
	w.view.SetErrorCallback(w.trouble)
	w.view.MessageCallback = func(text string, _ *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		w.hear(text)
	}
	w.view.ProcessFailedCallback = func(_ *edge.ICoreWebView2, args *edge.ICoreWebView2ProcessFailedEventArgs) {
		kind, _ := args.GetProcessFailedKind()
		slog.Warn("Процес WebView2 завершився", "kind", kind)
		switch kind {
		case edge.COREWEBVIEW2_PROCESS_FAILED_KIND_RENDER_PROCESS_EXITED:
			w.view.Navigate(w.program.url)
		case edge.COREWEBVIEW2_PROCESS_FAILED_KIND_BROWSER_PROCESS_EXITED:
			w.failure = errors.New("вікно програми несподівано закрилося")
			_, _, _ = destroyWindow.Call(w.handle)
		}
	}
	w.view.Embed(w.handle)
	w.embedded = true
	w.view.SetBackgroundColour(0x1C, 0x1B, 0x20, 0xFF)
	if controller := w.view.GetController().GetICoreWebView2Controller3(); controller != nil {
		// Без цього після перенесення на монітор з іншим масштабом сторінка лишилася б дрібною.
		_ = controller.PutShouldDetectMonitorScaleChanges(true)
	}
	if settings, err := w.view.GetSettings(); err == nil {
		_ = settings.PutAreDevToolsEnabled(false)
		_ = settings.PutIsStatusBarEnabled(false)
	}
	w.view.Init(pageScript)
	w.view.Resize()
	w.view.Navigate(w.program.url)
	w.view.Focus()
	if w.closing {
		w.close()
	}
}

// trouble викликає бібліотека WebView2, після чого завершує процес. Тому базу зупиняємо тут, а якщо
// вікна ще не було, даємо попрацювати у браузері.
func (w *window) trouble(err error) {
	slog.Error("Помилка WebView2", "error", err)
	code := 1
	if !w.embedded {
		_, _, _ = showWindow.Call(w.handle, windows.SW_HIDE)
		if w.failure = w.program.showInBrowser(); w.failure == nil {
			code = 0
		}
	}
	w.program.finish()
	if w.failure != nil {
		showError(w.program.explain(w.failure))
	}
	os.Exit(code)
}

func windowProcedure(handle, kind, wParam, lParam uintptr) uintptr {
	if w := theWindow; w != nil && w.handle == handle && w.receive(kind, wParam, lParam) {
		return 0
	}
	result, _, _ := defWindowProc.Call(handle, kind, wParam, lParam)
	return result
}

// receive повертає true, якщо Windows більше нічого не має робити з повідомленням.
func (w *window) receive(kind, wParam, lParam uintptr) bool {
	switch kind {
	case wmSize:
		if w.embedded {
			w.view.Resize()
		}
	case wmMove:
		if w.embedded {
			_ = w.view.NotifyParentWindowPositionChanged()
		}
	case wmSetFocus:
		if w.embedded {
			w.view.Focus()
		}
	case wmGetMinMaxInfo:
		// Четверта точка структури MINMAXINFO — найменший розмір вікна.
		limits := *(**[5][2]int32)(unsafe.Pointer(&lParam))
		limits[3] = [2]int32{w.scale(minWidth), w.scale(minHeight)}
	case wmDPIChanged:
		area := *(**rectangle)(unsafe.Pointer(&lParam))
		_, _, _ = setWindowPos.Call(w.handle, 0, uintptr(area.Left), uintptr(area.Top), uintptr(area.Right-area.Left), uintptr(area.Bottom-area.Top), 0x14) // без зміни порядку й активації
	case wmTimer:
		w.tick()
	case wmShowAgain:
		w.showAgain()
	case wmClose:
		w.close()
	case wmEndSession:
		if wParam != 0 {
			w.program.finish()
		}
	case wmDestroy:
		_, _, _ = postQuitMessage.Call(0)
	default:
		return false
	}
	return true
}

// tick закриває вікно, якщо застосунок зупинився через помилку або закінчив аудит у фоні.
func (w *window) tick() {
	select {
	case w.failure = <-w.program.failed:
		_, _, _ = destroyWindow.Call(w.handle)
		return
	case task := <-w.tasks:
		task()
	default:
	}
	if w.ticks++; w.hidden && w.ticks%ticksPerAuditCheck == 0 && !w.program.auditIsRunning() {
		_, _, _ = destroyWindow.Call(w.handle)
	}
}

// later відкладає дію до найближчого tick: обробник WebView2 не має чекати на інші вікна.
func (w *window) later(task func()) {
	select {
	case w.tasks <- task:
	default:
	}
}

// hear виконує прохання сторінки, які надсилає window.js.
func (w *window) hear(text string) {
	action, value, _ := strings.Cut(text, " ")
	switch action {
	case "open":
		if strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://") {
			w.later(func() { openFile(value) })
		}
	case "save":
		go func() {
			file, err := w.program.download(value)
			w.tasks <- func() { w.save(file, err) }
		}()
	case "open-saved":
		w.later(func() { openFile(w.saved) })
	case "show-saved":
		w.later(func() { revealFile(w.saved) })
	}
}

func (w *window) save(file *reportFile, err error) {
	if err != nil {
		message(w.handle, "Не вдалося підготувати файл.\n\n"+err.Error(), windows.MB_ICONERROR)
		return
	}
	path := askWhereToSave(w.handle, w.program.home.Settings.SaveFolder, file.name)
	if path == "" {
		_ = file.body.Close()
		return
	}
	w.program.home.Settings.SaveFolder = filepath.Dir(path)
	go func() {
		err := file.save(path)
		w.tasks <- func() {
			if err != nil {
				message(w.handle, err.Error(), windows.MB_ICONERROR)
				return
			}
			w.saved = path
			name, _ := json.Marshal(filepath.Base(path))
			w.view.Eval("dispatchEvent(new CustomEvent('seo-auditor-saved', {detail: " + string(name) + "}))")
		}
	}()
}

func (w *window) close() {
	if !w.embedded {
		w.closing = true
		return
	}
	w.remember()
	if w.program.auditIsRunning() {
		switch choose(w.handle, "Аудит ще триває",
			"Доробити у фоні\nВікно закриється, а програма завершиться сама, щойно аудит закінчиться.",
			"Зупинити аудит і вийти\nПеревірені сторінки збережуться, продовжити можна буде з історії.",
			"Повернутися до програми") {
		case 0:
			w.hidden = true
			_, _, _ = showWindow.Call(w.handle, windows.SW_HIDE)
			return
		case 1:
		default:
			return
		}
	}
	_, _, _ = destroyWindow.Call(w.handle)
}

func (w *window) showAgain() {
	w.hidden = false
	how := uintptr(swShow)
	if minimized, _, _ := isIconic.Call(w.handle); minimized != 0 {
		how = swRestore
	}
	_, _, _ = showWindow.Call(w.handle, how)
	_, _, _ = setForegroundWindow.Call(w.handle)
}

// showInBrowser — запасний варіант для Windows без WebView2: повідомлення замінює вікно програми.
func (p *program) showInBrowser() error {
	openFile(p.url)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			message(0, "SEO Auditor відкрито у вашому браузері.\n\nКоли закінчите роботу, натисніть OK — програма закриється.", windows.MB_ICONINFORMATION)
			if !p.auditIsRunning() || message(0, "Аудит ще триває. Зупинити його й закрити програму?", windows.MB_YESNO|windows.MB_ICONQUESTION) == idYes {
				return
			}
		}
	}()
	select {
	case <-closed:
		return nil
	case err := <-p.failed:
		return err
	}
}
