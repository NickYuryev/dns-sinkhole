// The Mac window around `sinkhole app`: starts the helper, shows its page, stops it on quit.
import AppKit
import WebKit

final class AppDelegate: NSObject, NSApplicationDelegate, WKNavigationDelegate, WKScriptMessageHandler {
    private var window: NSWindow!
    private var web: WKWebView!
    private let helper = Process()
    private let helperInput = Pipe() // the helper exits when this closes, even if we crash
    private var page: URL?
    private var quitting = false

    func applicationDidFinishLaunching(_ note: Notification) {
        buildMenu()
        let config = WKWebViewConfiguration()
        config.userContentController.add(self, name: "drag")
        web = WKWebView(frame: .zero, configuration: config)
        web.navigationDelegate = self
        // The page is see-through; macOS blurs what is behind the window.
        web.setValue(false, forKey: "drawsBackground")
        web.underPageBackgroundColor = .clear
        let smoke = NSVisualEffectView()
        smoke.material = .hudWindow
        smoke.blendingMode = .behindWindow
        smoke.state = .active
        web.autoresizingMask = [.width, .height]
        smoke.addSubview(web)

        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1080, height: 720),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                          backing: .buffered, defer: false)
        window.title = "Sinkhole"
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.appearance = NSAppearance(named: .darkAqua)
        window.isOpaque = false
        window.backgroundColor = .clear
        window.contentMinSize = NSSize(width: 780, height: 600)
        window.isReleasedWhenClosed = false
        window.contentView = smoke
        web.frame = smoke.bounds
        window.center()
        window.setFrameAutosaveName("main")
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        startHelper()
    }

    private func startHelper() {
        guard let bin = Bundle.main.url(forAuxiliaryExecutable: "sinkhole-helper") else { return fail("The app is incomplete. Build it again with make app.") }
        let output = Pipe()
        helper.executableURL = bin
        // Port 0 lets macOS choose, so nothing else can be in the way.
        helper.arguments = ["app", "--child", "--listen", "127.0.0.1:0"] + CommandLine.arguments.dropFirst()
        helper.standardInput = helperInput
        helper.standardOutput = output
        helper.terminationHandler = { [weak self] _ in
            DispatchQueue.main.async { if self?.quitting == false { self?.fail("Its helper stopped. Open Sinkhole again to restart it.") } }
        }
        var line = Data()
        output.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            line.append(data)
            guard data.isEmpty || line.contains(10) else { return }
            handle.readabilityHandler = nil
            let text = String(decoding: line, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
            guard let url = URL(string: text + "?native"), url.scheme == "http" else { return }
            DispatchQueue.main.async { self?.page = url; self?.web.load(URLRequest(url: url)) }
        }
        do { try helper.run() } catch { fail(error.localizedDescription) }
    }

    private func fail(_ text: String) {
        let alert = NSAlert()
        alert.messageText = "Sinkhole can’t continue"
        alert.informativeText = text
        alert.addButton(withTitle: "Quit")
        alert.runModal()
        NSApp.terminate(nil)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { true }
    func applicationSupportsSecureRestorableState(_ app: NSApplication) -> Bool { true }
    func applicationWillTerminate(_ note: Notification) {
        quitting = true
        try? helperInput.fileHandleForWriting.close() // the helper finishes any on/off change, then exits
    }

    func webView(_ web: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let url = action.request.url
        decisionHandler(url?.host == page?.host && url?.port == page?.port ? .allow : .cancel)
    }
    func userContentController(_ c: WKUserContentController, didReceive message: WKScriptMessage) {
        if let event = NSApp.currentEvent, NSEvent.pressedMouseButtons & 1 == 1 { window.performDrag(with: event) }
    }
    func webViewWebContentProcessDidTerminate(_ web: WKWebView) { web.reload() }

    // Without an Edit menu, Cmd-C, Cmd-V and Cmd-A do nothing in the text fields.
    private func buildMenu() {
        let bar = NSMenu()
        func menu(_ title: String, _ items: [(String, Selector, String)]) {
            let m = NSMenu(title: title)
            for (name, action, key) in items { m.addItem(withTitle: name, action: action, keyEquivalent: key) }
            let holder = NSMenuItem()
            holder.submenu = m
            bar.addItem(holder)
        }
        menu("Sinkhole", [("About Sinkhole", #selector(NSApplication.orderFrontStandardAboutPanel(_:)), ""),
                          ("Hide Sinkhole", #selector(NSApplication.hide(_:)), "h"),
                          ("Quit Sinkhole", #selector(NSApplication.terminate(_:)), "q")])
        menu("Edit", [("Undo", Selector(("undo:")), "z"), ("Redo", Selector(("redo:")), "Z"),
                      ("Cut", #selector(NSText.cut(_:)), "x"), ("Copy", #selector(NSText.copy(_:)), "c"),
                      ("Paste", #selector(NSText.paste(_:)), "v"), ("Select All", #selector(NSText.selectAll(_:)), "a")])
        menu("Window", [("Close", #selector(NSWindow.performClose(_:)), "w"),
                        ("Minimize", #selector(NSWindow.performMiniaturize(_:)), "m"),
                        ("Zoom", #selector(NSWindow.performZoom(_:)), "")])
        NSApp.mainMenu = bar
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
