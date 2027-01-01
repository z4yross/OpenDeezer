//go:build windows && (amd64 || arm64)

package deezerlogin

// The window is a plain Win32 window with a WebView2 in it, on a thread of its
// own (a WebView2 lives on the thread that created it, and that thread must
// pump messages). WebView2 is driven through its COM interfaces directly:
// go-webview2's wrapper has no navigation events, no way to close a
// controller, exits the process on any error and declares the asynchronous
// GetCookies as if it were synchronous. Only its loader is used, to find the
// installed runtime and create the environment.
//
// The method indexes below are positions in the vtables of WebView2.h (SDK
// 1.0.705.50 and later; all of them are frozen once published).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

// Supported reports whether this build can show the sign-in window.
func Supported() bool { return true }

// ---- COM plumbing ----

// comObject is any COM object WebView2 hands out: a pointer to a vtable.
type comObject struct{ vtbl *[96]uintptr }

// call invokes method idx. Out parameters must point into the heap (new), not
// the stack: the addresses travel as uintptr.
//
// A uintptr does not keep what it points at alive. A caller that passes the
// address of a Go value and does not use the value after the call must say
// runtime.KeepAlive(value) after it, or the collector may free the memory
// while the callee is still reading or writing it.
func (o *comObject) call(idx int, args ...uintptr) uintptr {
	a := make([]uintptr, 0, len(args)+1)
	a = append(a, uintptr(unsafe.Pointer(o)))
	a = append(a, args...)
	r, _, _ := syscall.SyscallN(o.vtbl[idx], a...)
	return r
}

func (o *comObject) addRef() { o.call(1) }

func (o *comObject) release() {
	if o != nil {
		o.call(2)
	}
}

func failed(hr uintptr) bool { return int32(hr) < 0 }

func hrError(what string, hr uintptr) error {
	return fmt.Errorf("%s: HRESULT 0x%08x", what, uint32(hr))
}

// str calls a getter with a single LPWSTR out parameter.
func (o *comObject) str(idx int) string {
	p := new(*uint16)
	hr := o.call(idx, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	if failed(hr) || *p == nil {
		return ""
	}
	s := windows.UTF16PtrToString(*p)
	windows.CoTaskMemFree(unsafe.Pointer(*p))
	return s
}

// obj calls a getter with a single interface out parameter.
func (o *comObject) obj(idx int) *comObject {
	p := new(*comObject)
	hr := o.call(idx, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	if failed(hr) {
		return nil
	}
	return *p
}

// Method indexes (IUnknown takes 0 to 2).
const (
	envCreateController = 3

	ctlPutIsVisible                   = 4
	ctlPutBounds                      = 6
	ctlMoveFocus                      = 12
	ctlNotifyParentPosChanged         = 23
	ctlClose                          = 24
	ctlGetCoreWebView2                = 25
	wvGetSettings                     = 3
	wvNavigate                        = 5
	wvAddNavigationStarting           = 7
	wvAddPermissionRequested          = 23
	wvAddNewWindowRequested           = 44
	wv2GetCookieManager               = 66
	setPutIsWebMessageEnabled         = 6
	setPutIsStatusBarEnabled          = 10
	setPutAreDevToolsEnabled          = 12
	setPutAreHostObjectsAllow         = 16
	navArgsGetURI                     = 3
	navArgsPutCancel                  = 8
	newWinArgsGetURI                  = 3
	newWinArgsPutHandled              = 6
	permArgsPutState                  = 7
	cookiesGetCookies                 = 5
	cookiesDeleteAll                  = 10
	cookieListGetCount                = 3
	cookieListGetValueAtIndex         = 4
	cookieGetName                     = 3
	cookieGetValue                    = 4
	cookieGetDomain                   = 6
	permissionStateDeny               = 2
	moveFocusProgrammatic             = 0
	eNoInterface              uintptr = 0x80004002
)

var (
	iidIUnknown       = windows.GUID{Data1: 0, Data2: 0, Data3: 0, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidCoreWebView2_2 = windows.GUID{Data1: 0x9E8F0CF8, Data2: 0xE670, Data3: 0x4B5E,
		Data4: [8]byte{0xB2, 0xBC, 0x73, 0xE0, 0x61, 0xE3, 0x18, 0x4C}}
	iidCoreWebView2_4 = windows.GUID{Data1: 0x20d02d59, Data2: 0x6df2, Data3: 0x42dc,
		Data4: [8]byte{0xbd, 0x06, 0xf9, 0x8a, 0x69, 0x4b, 0x13, 0x02}}
)

// ICoreWebView2_4.add_DownloadStarting and
// ICoreWebView2DownloadStartingEventArgs.put_Cancel.
const (
	wv4AddDownloadStarting = 75
	downloadArgsPutCancel  = 5
)

// downloadsBlocked counts the downloads the windows refused (tests).
var downloadsBlocked atomic.Int32

// handler is a COM callback object implemented here: IUnknown plus Invoke
// with two arguments. Handlers are package globals that live forever, so the
// reference count is not kept and WebView2 can release them whenever it likes.
type handler struct {
	vtbl *[4]uintptr
	// One of the two, by kind of handler.
	event  func(w *window, sender, args *comObject)
	result func(w *window, hr uintptr, obj *comObject)
}

func handlerQueryInterface(this *handler, riid *windows.GUID, out *unsafe.Pointer) uintptr {
	if out == nil {
		return 0x80004003 // E_POINTER
	}
	if riid != nil && *riid == iidIUnknown {
		*out = unsafe.Pointer(this)
		return 0
	}
	*out = nil
	return eNoInterface
}

func handlerRef(*handler) uintptr { return 1 }

func handlerInvokeEvent(this *handler, sender, args *comObject) uintptr {
	if w := current.Load(); w != nil && this.event != nil {
		this.event(w, sender, args)
	}
	return 0
}

func handlerInvokeResult(this *handler, hr uintptr, obj *comObject) uintptr {
	if w := current.Load(); w != nil && this.result != nil {
		this.result(w, hr, obj)
	}
	return 0
}

// ---- Win32 ----

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	pRegisterClassEx     = user32.NewProc("RegisterClassExW")
	pCreateWindowEx      = user32.NewProc("CreateWindowExW")
	pDefWindowProc       = user32.NewProc("DefWindowProcW")
	pDestroyWindow       = user32.NewProc("DestroyWindow")
	pShowWindow          = user32.NewProc("ShowWindow")
	pSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	pGetMessage          = user32.NewProc("GetMessageW")
	pTranslateMessage    = user32.NewProc("TranslateMessage")
	pDispatchMessage     = user32.NewProc("DispatchMessageW")
	pPostMessage         = user32.NewProc("PostMessageW")
	pPostThreadMessage   = user32.NewProc("PostThreadMessageW")
	pSendMessage         = user32.NewProc("SendMessageW")
	pSetTimer            = user32.NewProc("SetTimer")
	pKillTimer           = user32.NewProc("KillTimer")
	pGetClientRect       = user32.NewProc("GetClientRect")
	pGetWindowRect       = user32.NewProc("GetWindowRect")
	pGetDpiForWindow     = user32.NewProc("GetDpiForWindow")
	pGetDpiForSystem     = user32.NewProc("GetDpiForSystem")
	pMonitorFromWindow   = user32.NewProc("MonitorFromWindow")
	pGetMonitorInfo      = user32.NewProc("GetMonitorInfoW")
	pLoadCursor          = user32.NewProc("LoadCursorW")
	pFindWindowEx        = user32.NewProc("FindWindowExW")
	pIsWindowVisible     = user32.NewProc("IsWindowVisible")
	pGetWindow           = user32.NewProc("GetWindow")
	pGetWindowThreadPID  = user32.NewProc("GetWindowThreadProcessId")
	pGetClassLongPtr     = user32.NewProc("GetClassLongPtrW")
	pGetModuleHandle     = kernel32.NewProc("GetModuleHandleW")
	pCreateSolidBrush    = gdi32.NewProc("CreateSolidBrush")
	pDwmSetWindowAttr    = dwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	wmDestroy  = 0x0002
	wmMove     = 0x0003
	wmSize     = 0x0005
	wmSetFocus = 0x0007
	wmClose    = 0x0010
	wmSetIcon  = 0x0080
	wmTimer    = 0x0113
	wmMoving   = 0x0216
	wmCancel   = 0x8000 + 1 // WM_APP + 1: Run's context is done
	wmHook     = 0x8000 + 2 // WM_APP + 2: run testHook (tests only)
	wmFinish   = 0x8000 + 3 // WM_APP + 3, to the thread: the window is gone, close the web view

	// Caption, close box, resizable; no minimise or maximise box.
	windowStyle = 0x00000000 | 0x00C00000 | 0x00080000 | 0x00040000

	cwUseDefault = 0x80000000
	swShow       = 5
	idcArrow     = 32512
	gwOwner      = 4
	gclpHIcon    = ^uintptr(13) // -14
	gclpHIconSm  = ^uintptr(33) // -34

	dwmUseImmersiveDarkMode = 20
	monitorDefaultToNearest = 2

	pollTimer    = 1
	pollEvery    = 700 // ms, like the native Windows frontend
	abandonAfter = 3000

	className = "OpenDeezerSignIn"
	// The UI's background (#0b0a24) as a COLORREF, shown until the page paints.
	backgroundColour = 0x00240a0b
)

type rect struct{ left, top, right, bottom int32 }

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ x, y int32 }
}

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type monitorInfo struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
}

// MainWindow returns the first visible, unowned top-level window of this
// process (the application's main window), or 0.
func MainWindow() uintptr {
	self := windows.GetCurrentProcessId()
	var h uintptr
	for i := 0; i < 4096; i++ {
		h, _, _ = pFindWindowEx.Call(0, h, 0, 0)
		if h == 0 {
			return 0
		}
		pid := new(uint32)
		pGetWindowThreadPID.Call(h, uintptr(unsafe.Pointer(pid)))
		if *pid != self {
			continue
		}
		if visible, _, _ := pIsWindowVisible.Call(h); visible == 0 {
			continue
		}
		if owner, _, _ := pGetWindow.Call(h, gwOwner); owner != 0 {
			continue
		}
		if w := current.Load(); w != nil && w.hwnd == h {
			continue
		}
		return h
	}
	return 0
}

// ---- process-wide state ----

// startURL is the page a window opens. A variable for the live test only,
// which starts on a page the navigation filter must refuse.
var startURL = LoginURL

// testHook, set by the live test only, runs on the window's thread when the
// window gets wmHook.
var testHook func(w *window)

var (
	runMu   sync.Mutex             // one window at a time
	current atomic.Pointer[window] // the open window; its thread owns it

	setupOnce sync.Once
	setupErr  error
	hInstance uintptr
	cookieURL *uint16

	onController, onCookies, onNavigation, onNewWindow, onPermission, onDownload *handler
)

func setup() error {
	setupOnce.Do(func() {
		qi := windows.NewCallback(handlerQueryInterface)
		ref := windows.NewCallback(handlerRef)
		eventVtbl := &[4]uintptr{qi, ref, ref, windows.NewCallback(handlerInvokeEvent)}
		resultVtbl := &[4]uintptr{qi, ref, ref, windows.NewCallback(handlerInvokeResult)}
		onController = &handler{vtbl: resultVtbl, result: (*window).controllerCreated}
		onCookies = &handler{vtbl: resultVtbl, result: (*window).cookiesRead}
		onNavigation = &handler{vtbl: eventVtbl, event: (*window).navigationStarting}
		onNewWindow = &handler{vtbl: eventVtbl, event: (*window).newWindowRequested}
		onPermission = &handler{vtbl: eventVtbl, event: (*window).permissionRequested}
		onDownload = &handler{vtbl: eventVtbl, event: (*window).downloadStarting}

		cookieURL, _ = windows.UTF16PtrFromString(CookieURL)

		hInstance, _, _ = pGetModuleHandle.Call(0)
		cursor, _, _ := pLoadCursor.Call(0, idcArrow)
		brush, _, _ := pCreateSolidBrush.Call(backgroundColour)
		name, _ := windows.UTF16PtrFromString(className)
		wc := &wndClassEx{
			wndProc:    windows.NewCallback(wndProc),
			instance:   hInstance,
			cursor:     cursor,
			background: brush,
			className:  name,
		}
		wc.size = uint32(unsafe.Sizeof(*wc))
		if atom, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(wc))); atom == 0 {
			setupErr = fmt.Errorf("register window class: %w", err)
		}
	})
	return setupErr
}

// window is one sign-in window. Everything but arl and err (read by Run once
// the thread is done) belongs to the window's thread.
type window struct {
	cfg  Config
	dir  string
	hwnd uintptr

	env, controller, webview, cookies *comObject

	creating   bool // the environment or the controller is still being made
	destroyed  bool
	abandoning bool // destroyed while creating: the wait for the web view has a deadline
	polling    bool // a GetCookies call is in flight

	arl      string
	signedIn bool // Site windows: the user is signed in
	err      error
}

// site is the window's Site, nil for the Deezer sign-in.
func (w *window) site() *Site { return w.cfg.Site }

func (w *window) allowed(raw string) bool {
	if s := w.site(); s != nil {
		return s.Allowed != nil && s.Allowed(raw)
	}
	return Allowed(raw)
}

// Run shows the sign-in window and blocks until the user is signed in (the
// ARL is returned), closes the window (ErrClosed) or ctx is done (ctx.Err()).
// Only one window can be open at a time (ErrBusy). The web profile the window
// used is deleted in the background once it is gone; see Wait.
func (c Config) Run(ctx context.Context) (string, error) {
	if !runMu.TryLock() {
		return "", ErrBusy
	}
	defer runMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := setup(); err != nil {
		return "", err
	}
	if c.Site != nil {
		return c.runSite(ctx)
	}
	if c.Dir == "" {
		return "", errors.New("deezerlogin: no profile directory")
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(c.Dir, "p-")
	if err != nil {
		return "", err
	}
	defer removeProfile(dir)

	w := &window{cfg: c, dir: dir}
	w.show(ctx)

	switch {
	case w.arl != "":
		return w.arl, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case w.err != nil:
		return "", w.err
	}
	return "", ErrClosed
}

// show runs the window on its thread and waits until it is gone.
func (w *window) show(ctx context.Context) {
	ready := make(chan uintptr, 1)
	done := make(chan struct{})
	go w.thread(ready, done)

	if hwnd := <-ready; hwnd != 0 {
		select {
		case <-done:
		case <-ctx.Done():
			pPostMessage.Call(hwnd, wmCancel, 0, 0)
		}
	}
	<-done
}

// runSite is Run for a Site: the profile is the site's and is kept.
func (c Config) runSite(ctx context.Context) (string, error) {
	s := c.Site
	if s.Profile == "" || s.StartURL == "" || s.CookieURL == "" || s.Allowed == nil || s.SignedIn == nil {
		return "", errors.New("deezerlogin: incomplete site")
	}
	w := &window{cfg: c, dir: s.Profile}
	w.show(ctx)
	switch {
	case w.signedIn:
		return "", nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case w.err != nil:
		return "", w.err
	}
	return "", ErrClosed
}

func (w *window) thread(ready chan<- uintptr, done chan<- struct{}) {
	// Never unlocked: the thread, with its COM apartment and its message
	// queue, ends with this goroutine.
	runtime.LockOSThread()
	defer close(done)
	announced := false
	defer func() {
		if r := recover(); r != nil {
			w.err = errors.New("the sign-in window failed unexpectedly")
			if w.hwnd != 0 && !w.destroyed {
				pDestroyWindow.Call(w.hwnd)
			}
		}
		current.Store(nil)
		if !announced {
			ready <- 0
		}
	}()

	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		// S_FALSE (already initialised) is reported as an error too; only a
		// real failure matters, and creating the environment will show it.
		w.cfg.logf("sign-in window: CoInitializeEx: %v", err)
	}
	defer windows.CoUninitialize()

	if err := w.create(); err != nil {
		w.err = err
		return
	}
	current.Store(w)
	pShowWindow.Call(w.hwnd, swShow)
	pSetForegroundWindow.Call(w.hwnd)
	announced = true
	ready <- w.hwnd

	w.creating = true
	var err error
	if s := w.site(); s != nil {
		// The same options as the main window's environment on this folder,
		// or WebView2 refuses to make a second one.
		err = webviewloader.CreateCoreWebView2EnvironmentWithOptions(w, webviewloader.WithBrowserExecutableFolder(""),
			webviewloader.WithUserDataFolder(w.dir), webviewloader.WithAdditionalBrowserArguments(s.BrowserArgs))
	} else {
		err = webviewloader.CreateCoreWebView2EnvironmentWithOptions(w, webviewloader.WithUserDataFolder(w.dir))
	}
	if err != nil {
		w.creating = false
		w.fail(fmt.Errorf("WebView2: %w", err))
	}

	m := new(msg)
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if w.destroyed && m.hwnd == 0 {
			if m.message == wmTimer {
				break // the web view never arrived: stop waiting for it
			}
			if m.message == wmFinish {
				if w.finish() {
					break
				}
				continue
			}
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(m)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(m)))
	}
	w.finish() // whatever a loop that ended early left open
	w.env.release()
	w.env = nil
}

// create makes the native window, centred on its owner.
func (w *window) create() error {
	var owner uintptr
	if w.cfg.Owner != nil {
		owner = w.cfg.Owner()
	}
	dpi, _, _ := pGetDpiForSystem.Call()
	if owner != 0 {
		if d, _, _ := pGetDpiForWindow.Call(owner); d != 0 {
			dpi = d
		}
	}
	if dpi == 0 {
		dpi = 96
	}
	width, height := int32(520*dpi/96), int32(760*dpi/96)
	x, y := int32(-1), int32(-1)
	if owner != 0 {
		or, mi := new(rect), &monitorInfo{}
		mi.size = uint32(unsafe.Sizeof(*mi))
		mon, _, _ := pMonitorFromWindow.Call(owner, monitorDefaultToNearest)
		okRect, _, _ := pGetWindowRect.Call(owner, uintptr(unsafe.Pointer(or)))
		okMon, _, _ := pGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(mi)))
		if okRect != 0 && okMon != 0 {
			width = min(width, mi.work.right-mi.work.left)
			height = min(height, mi.work.bottom-mi.work.top)
			x = or.left + (or.right-or.left-width)/2
			y = or.top + (or.bottom-or.top-height)/2
			x = max(mi.work.left, min(x, mi.work.right-width))
			y = max(mi.work.top, min(y, mi.work.bottom-height))
		}
	}
	px, py := uintptr(cwUseDefault), uintptr(cwUseDefault)
	if x != -1 || y != -1 {
		px, py = uintptr(x), uintptr(y)
	}
	title := w.cfg.Title
	if title == "" {
		title = "Sign in to Deezer"
	}
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	classPtr, _ := windows.UTF16PtrFromString(className)
	hwnd, _, callErr := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(classPtr)), uintptr(unsafe.Pointer(titlePtr)),
		windowStyle, px, py, uintptr(width), uintptr(height), owner, 0, hInstance, 0)
	if hwnd == 0 {
		return fmt.Errorf("create window: %w", callErr)
	}
	w.hwnd = hwnd
	dark := new(int32)
	*dark = 1
	pDwmSetWindowAttr.Call(hwnd, dwmUseImmersiveDarkMode, uintptr(unsafe.Pointer(dark)), 4)
	if owner != 0 {
		if icon, _, _ := pGetClassLongPtr.Call(owner, gclpHIcon); icon != 0 {
			pSendMessage.Call(hwnd, wmSetIcon, 1, icon)
		}
		if icon, _, _ := pGetClassLongPtr.Call(owner, gclpHIconSm); icon != 0 {
			pSendMessage.Call(hwnd, wmSetIcon, 0, icon)
		}
	}
	return nil
}

// fail closes the window with an error.
func (w *window) fail(err error) {
	if w.err == nil {
		w.err = err
	}
	w.close()
}

// close asks the window to go away. It only posts a message: most callers are
// inside a WebView2 callback, and a web view must not be closed from within
// one of its own callbacks (WebView2 keeps using it when the callback returns,
// which crashed the process on the first real sign-in).
func (w *window) close() {
	if !w.destroyed {
		pPostMessage.Call(w.hwnd, wmCancel, 0, 0)
	}
}

func wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	w := current.Load()
	if w == nil || w.hwnd != hwnd {
		r, _, _ := pDefWindowProc.Call(hwnd, message, wParam, lParam)
		return r
	}
	switch message {
	case wmSize:
		w.resize()
	case wmMove, wmMoving:
		if w.controller != nil {
			w.controller.call(ctlNotifyParentPosChanged)
		}
	case wmSetFocus:
		if w.controller != nil {
			w.controller.call(ctlMoveFocus, moveFocusProgrammatic)
		}
	case wmTimer:
		if wParam == pollTimer {
			w.poll()
			return 0
		}
	case wmHook:
		if testHook != nil {
			testHook(w)
		}
		return 0
	case wmCancel:
		pDestroyWindow.Call(hwnd)
		return 0
	case wmClose:
		if w.err == nil {
			w.err = ErrClosed
		}
		pDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		w.teardown()
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, message, wParam, lParam)
	return r
}

// teardown runs when the native window is destroyed. It closes nothing itself
// (WM_DESTROY can arrive inside a WebView2 callback, when the owner window
// goes away): it tells the message loop to, see finish.
func (w *window) teardown() {
	if w.destroyed {
		return
	}
	w.destroyed = true
	pKillTimer.Call(w.hwnd, pollTimer)
	w.postFinish()
}

// postFinish queues wmFinish for the thread's message loop.
func (w *window) postFinish() {
	pPostThreadMessage.Call(uintptr(windows.GetCurrentThreadId()), wmFinish, 0, 0)
}

// finish runs from the message loop, outside every callback, once the window
// is destroyed: the web session is wiped and the web view closed. It reports
// whether the loop may end; when the web view is still being created it has
// to be waited for, so that it can be closed too (an abandoned one keeps its
// browser process and the profile alive), but not forever.
func (w *window) finish() bool {
	if w.cookies != nil {
		if w.site() == nil {
			w.cookies.call(cookiesDeleteAll) // the profile is deleted too; this is the belt
		}
		w.cookies.release()
		w.cookies = nil
	}
	if w.webview != nil {
		w.webview.release()
		w.webview = nil
	}
	if w.controller != nil {
		w.controller.call(ctlClose)
		w.controller.release()
		w.controller = nil
	}
	if w.creating {
		if !w.abandoning {
			w.abandoning = true
			pSetTimer.Call(0, 0, abandonAfter, 0)
		}
		return false
	}
	return true
}

func (w *window) resize() {
	if w.controller == nil || w.destroyed {
		return
	}
	r := new(rect)
	if ok, _, _ := pGetClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(r))); ok == 0 {
		return
	}
	if runtime.GOARCH == "arm64" {
		// A 16-byte struct travels in two registers there, not by reference.
		words := (*[2]uintptr)(unsafe.Pointer(r))
		w.controller.call(ctlPutBounds, words[0], words[1])
		return
	}
	w.controller.call(ctlPutBounds, uintptr(unsafe.Pointer(r)))
	runtime.KeepAlive(r) // nothing else uses r after its address was taken
}

// EnvironmentCompleted is called by the loader, on the window's thread, with
// the WebView2 environment of the throwaway profile.
func (w *window) EnvironmentCompleted(errorCode webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	if env == nil || errorCode < 0 {
		w.creating = false
		if w.destroyed {
			w.postFinish()
		} else {
			w.fail(hrError("WebView2 environment", uintptr(uint32(errorCode))))
		}
		return 0
	}
	if w.destroyed {
		w.creating = false
		w.postFinish()
		return 0
	}
	w.env = (*comObject)(unsafe.Pointer(env))
	w.env.addRef()
	hr := w.env.call(envCreateController, w.hwnd, uintptr(unsafe.Pointer(onController)))
	runtime.KeepAlive(onController)
	if failed(hr) {
		w.creating = false
		w.fail(hrError("WebView2 controller", hr))
	}
	return 0
}

func (w *window) controllerCreated(hr uintptr, controller *comObject) {
	if !w.creating {
		return
	}
	w.creating = false
	if w.destroyed {
		// Too late: keep it only for finish to close it, outside this callback.
		if !failed(hr) && controller != nil {
			controller.addRef()
			w.controller = controller
		}
		w.postFinish()
		return
	}
	if failed(hr) || controller == nil {
		w.fail(hrError("WebView2 controller", hr))
		return
	}
	controller.addRef()
	w.controller = controller
	if w.webview = controller.obj(ctlGetCoreWebView2); w.webview == nil {
		w.fail(errors.New("WebView2: no web view"))
		return
	}

	// The page gets nothing from the app: no messages, no host objects, no
	// dev tools.
	if s := w.webview.obj(wvGetSettings); s != nil {
		s.call(setPutIsWebMessageEnabled, 0)
		s.call(setPutAreHostObjectsAllow, 0)
		s.call(setPutAreDevToolsEnabled, 0)
		s.call(setPutIsStatusBarEnabled, 0)
		s.release()
	}
	token := new(int64)
	for _, reg := range []struct {
		idx int
		h   *handler
	}{
		{wvAddNavigationStarting, onNavigation},
		{wvAddNewWindowRequested, onNewWindow},
		{wvAddPermissionRequested, onPermission},
	} {
		hr := w.webview.call(reg.idx, uintptr(unsafe.Pointer(reg.h)), uintptr(unsafe.Pointer(token)))
		runtime.KeepAlive(reg.h)
		runtime.KeepAlive(token) // the registration token is written and never read
		if failed(hr) {
			// Without its navigation filter the window must not be used.
			w.fail(hrError("WebView2 events", hr))
			return
		}
	}

	// No downloads: nothing a sign-in needs, and a file from the page would
	// land on the computer (ICoreWebView2_4, runtime 92 and later).
	wv4 := new(*comObject)
	hr = w.webview.call(0, uintptr(unsafe.Pointer(&iidCoreWebView2_4)), uintptr(unsafe.Pointer(wv4)))
	runtime.KeepAlive(wv4)
	if failed(hr) || *wv4 == nil {
		w.fail(errors.New("the installed WebView2 runtime is too old to block downloads"))
		return
	}
	hr = (*wv4).call(wv4AddDownloadStarting, uintptr(unsafe.Pointer(onDownload)), uintptr(unsafe.Pointer(token)))
	runtime.KeepAlive(onDownload)
	runtime.KeepAlive(token)
	(*wv4).release()
	if failed(hr) {
		w.fail(hrError("WebView2 downloads", hr))
		return
	}

	// The cookie manager is on ICoreWebView2_2 (runtime 88 and later).
	wv2 := new(*comObject)
	hr = w.webview.call(0, uintptr(unsafe.Pointer(&iidCoreWebView2_2)), uintptr(unsafe.Pointer(wv2)))
	runtime.KeepAlive(wv2)
	if failed(hr) || *wv2 == nil {
		w.fail(errors.New("the installed WebView2 runtime is too old to read cookies"))
		return
	}
	w.cookies = (*wv2).obj(wv2GetCookieManager)
	(*wv2).release()
	if w.cookies == nil {
		w.fail(errors.New("WebView2: no cookie manager"))
		return
	}

	w.resize()
	w.controller.call(ctlPutIsVisible, 1)
	target := startURL
	if s := w.site(); s != nil {
		target = s.StartURL
	}
	start, err := windows.UTF16PtrFromString(target)
	if err != nil {
		w.fail(err)
		return
	}
	hr = w.webview.call(wvNavigate, uintptr(unsafe.Pointer(start)))
	runtime.KeepAlive(start)
	if failed(hr) {
		w.fail(hrError("WebView2 navigate", hr))
		return
	}
	w.controller.call(ctlMoveFocus, moveFocusProgrammatic)
	pSetTimer.Call(w.hwnd, pollTimer, pollEvery, 0)
}

// navigationStarting cancels every top-level navigation, redirects included,
// that leaves Deezer.
func (w *window) navigationStarting(_, args *comObject) {
	if args == nil {
		return
	}
	if uri := args.str(navArgsGetURI); !w.allowed(uri) {
		args.call(navArgsPutCancel, 1)
		w.cfg.logf("sign-in window: blocked navigation to %s", hostOf(uri))
	}
}

// newWindowRequested never lets the page open a window. A Deezer link that
// wanted one (target=_blank) opens in this window instead.
func (w *window) newWindowRequested(_, args *comObject) {
	if args == nil {
		return
	}
	args.call(newWinArgsPutHandled, 1)
	uri := args.str(newWinArgsGetURI)
	if !w.allowed(uri) {
		w.cfg.logf("sign-in window: blocked a new window for %s", hostOf(uri))
		return
	}
	if p, err := windows.UTF16PtrFromString(uri); err == nil && w.webview != nil {
		w.webview.call(wvNavigate, uintptr(unsafe.Pointer(p)))
		runtime.KeepAlive(p)
	}
}

// downloadStarting cancels every download.
func (w *window) downloadStarting(_, args *comObject) {
	if args != nil {
		args.call(downloadArgsPutCancel, 1)
		downloadsBlocked.Add(1)
		w.cfg.logf("sign-in window: blocked a download")
	}
}

// permissionRequested denies everything (camera, location, notifications...).
func (w *window) permissionRequested(_, args *comObject) {
	if args != nil {
		args.call(permArgsPutState, permissionStateDeny)
	}
}

// poll asks the cookie store for Deezer's cookies; cookiesRead gets them.
func (w *window) poll() {
	if w.cookies == nil || w.polling || w.destroyed {
		return
	}
	u := cookieURL
	if s := w.site(); s != nil {
		var err error
		if u, err = windows.UTF16PtrFromString(s.CookieURL); err != nil {
			return
		}
	}
	w.polling = true
	hr := w.cookies.call(cookiesGetCookies, uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(onCookies)))
	runtime.KeepAlive(u)
	runtime.KeepAlive(onCookies)
	if failed(hr) {
		w.polling = false
	}
}

func (w *window) cookiesRead(hr uintptr, list *comObject) {
	w.polling = false
	if failed(hr) || list == nil || w.destroyed {
		return
	}
	count := new(uint32)
	hr = list.call(cookieListGetCount, uintptr(unsafe.Pointer(count)))
	runtime.KeepAlive(count)
	if failed(hr) {
		return
	}
	for i := uint32(0); i < *count; i++ {
		c := new(*comObject)
		hr := list.call(cookieListGetValueAtIndex, uintptr(i), uintptr(unsafe.Pointer(c)))
		runtime.KeepAlive(c)
		if failed(hr) || *c == nil {
			continue
		}
		if s := w.site(); s != nil {
			// Names and domains only: the values are the user's Google session.
			in := s.SignedIn((*c).str(cookieGetName), (*c).str(cookieGetDomain))
			(*c).release()
			if in {
				w.signedIn = true
				w.close()
				return
			}
			continue
		}
		value := ""
		if (*c).str(cookieGetName) == CookieName {
			if v := (*c).str(cookieGetValue); sessionCookie(CookieName, (*c).str(cookieGetDomain), v) {
				value = v
			}
		}
		(*c).release()
		if value != "" {
			w.arl = value
			w.close() // signed in: the window has done its job
			return
		}
	}
}

func (c Config) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}
