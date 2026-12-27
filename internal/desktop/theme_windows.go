package desktop

import (
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	dwmSetWindowAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	createSolidBrush      = gdi32.NewProc("CreateSolidBrush")
	deleteObject          = gdi32.NewProc("DeleteObject")
	setClassLongPtr       = user32.NewProc("SetClassLongPtrW")
	gdi32                 = windows.NewLazySystemDLL("gdi32.dll")
)

const (
	dwmDarkMode     = 20
	dwmCaptionColor = 35 // з Windows 11; Windows 10 цього не вміє і лишає звичайну рамку
	dwmTextColor    = 36
)

type color struct{ R, G, B uint8 }

// ref записує колір так, як його читає Windows: 0x00BBGGRR.
func (c color) ref() uint32 { return uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 }

// theme — кольори рамки й тла вікна. Ті самі, що в меню й тлі сторінок (web/static/app.css):
// тоді рамка продовжує програму, а під час запуску нічого не блимає.
type theme struct {
	dark                      bool
	caption, text, background color
}

var (
	darkTheme  = theme{true, color{0x14, 0x14, 0x15}, color{0xCF, 0xCD, 0xC9}, color{0x19, 0x19, 0x1A}}
	lightTheme = theme{false, color{0xF2, 0xF1, 0xEE}, color{0x42, 0x40, 0x3C}, color{0xFB, 0xFA, 0xF9}}
)

// systemTheme повторює вибір у налаштуваннях Windows «Кольори»: за ним сторінку фарбує і WebView2.
func systemTheme() theme {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return lightTheme
	}
	defer key.Close()
	if light, _, err := key.GetIntegerValue("AppsUseLightTheme"); err == nil && light == 0 {
		return darkTheme
	}
	return lightTheme
}

// dress фарбує рамку й тло вікна під тему. Його повторюють, коли тему змінюють під час роботи.
func (w *window) dress(look theme) {
	w.look = look
	set := func(attribute uintptr, value uint32) {
		_, _, _ = dwmSetWindowAttribute.Call(w.handle, attribute, uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value))
	}
	dark := uint32(0)
	if look.dark {
		dark = 1
	}
	set(dwmDarkMode, dark)
	set(dwmCaptionColor, look.caption.ref())
	set(dwmTextColor, look.text.ref())
	brush, _, _ := createSolidBrush.Call(uintptr(look.background.ref()))
	const classBackground = ^uintptr(9) // GCLP_HBRBACKGROUND = -10
	if old, _, _ := setClassLongPtr.Call(w.handle, classBackground, brush); old != 0 {
		_, _, _ = deleteObject.Call(old)
	}
	if w.embedded {
		w.view.SetBackgroundColour(look.background.R, look.background.G, look.background.B, 0xFF)
	}
}
