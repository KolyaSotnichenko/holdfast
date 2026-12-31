// Вікно застосунку (розділ 20 SPEC). Сторінки лежать у застосунку й мають власну схему адреси.
#import <Cocoa/Cocoa.h>
#import <Security/Security.h>
#import <ServiceManagement/ServiceManagement.h>
#import <WebKit/WebKit.h>
#include "_cgo_export.h"
#include "shell.h"

// Адреса з localhost, бо лише таку WebKit вважає безпечною, а без цього немає navigator.locks.
static NSString *const kScheme = @"holdfast-app";
static NSString *const kHost = @"localhost";
static NSString *const kHome = @"holdfast-app://localhost/index.html";

static BOOL isOwn(NSURL *url) {
  return [url.scheme isEqualToString:kScheme] && [url.host isEqualToString:kHost] && url.port == nil;
}

static void openOutside(NSURL *url) {
  if ([@[ @"http", @"https" ] containsObject:url.scheme.lowercaseString]) [NSWorkspace.sharedWorkspace openURL:url];
}

@interface Shell : NSObject <NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKURLSchemeHandler, WKScriptMessageHandlerWithReply>
@property NSWindow *window;
@property WKWebView *web;
@property BOOL sharing;
@property id<NSObject> awake;
@property NSString *pending; // сторінка, яку попросили до появи вікна
@property dispatch_queue_t calls;
#ifdef HOLDFAST_TEST
@property WKFrameInfo *stranger; // рамка, якій міст відмовив
#endif
@end

static Shell *shell;

@implementation Shell

- (void)applicationWillFinishLaunching:(NSNotification *)note {
  [self buildMenu];
}

- (void)applicationDidFinishLaunching:(NSNotification *)note {
  self.calls = dispatch_queue_create("holdfast.calls", DISPATCH_QUEUE_CONCURRENT);
  WKWebViewConfiguration *config = [WKWebViewConfiguration new];
  [config setURLSchemeHandler:self forURLScheme:kScheme];
  config.preferences.javaScriptCanOpenWindowsAutomatically = NO;
  [config.userContentController addScriptMessageHandlerWithReply:self contentWorld:WKContentWorld.pageWorld name:@"holdfast"];
  self.web = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, 900, 720) configuration:config];
  self.web.navigationDelegate = self;
  self.web.UIDelegate = self;
  self.window = [[NSWindow alloc] initWithContentRect:self.web.frame
                                            styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable
                                              backing:NSBackingStoreBuffered
                                                defer:NO];
  self.window.title = @"Holdfast";
  self.window.releasedWhenClosed = NO;
  self.window.delegate = self;
  self.window.contentMinSize = NSMakeSize(340, 420);
  self.window.contentView = self.web;
  [self.window center];
  self.window.frameAutosaveName = @"main";
  [self.web loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:self.pending ?: kHome]]];
  // Запущений разом із комп'ютером застосунок лише ділиться місцем і вікна не показує.
  NSAppleEventDescriptor *event = NSAppleEventManager.sharedAppleEventManager.currentAppleEvent;
  BOOL atLogin = event.eventID == kAEOpenApplication && [event paramDescriptorForKeyword:keyAEPropData].enumCodeValue == keyAELaunchedAsLogInItem;
  if (!atLogin) [self showWindow];
#ifdef HOLDFAST_TEST
  [self serveTests];
#endif
}

- (void)showWindow {
  [self.window makeKeyAndOrderFront:nil];
  [NSApp activateIgnoringOtherApps:YES];
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)app hasVisibleWindows:(BOOL)visible {
  if (!visible) [self showWindow];
  return YES;
}

// Доки людина ділиться місцем, закрите вікно не зупиняє застосунку.
- (BOOL)windowShouldClose:(NSWindow *)window {
  if (self.sharing) [window orderOut:nil];
  else [NSApp terminate:nil];
  return NO;
}

- (void)applicationWillTerminate:(NSNotification *)note {
  hfClose();
}

- (BOOL)applicationSupportsSecureRestorableState:(NSApplication *)app {
  return YES;
}

// GUI-4: holdfast://chat#КОД і holdfast://site#КОД.
- (void)application:(NSApplication *)app openURLs:(NSArray<NSURL *> *)urls {
  NSString *text = urls.firstObject.absoluteString;
  NSRegularExpression *link = [NSRegularExpression regularExpressionWithPattern:@"^holdfast(?:-test)?:(?://)?(chat|site)?/?#((?:hfspace1|hfinvite1)\\.[^\\s\"<>]+)$" options:0 error:nil];
  NSTextCheckingResult *found = text == nil ? nil : [link firstMatchInString:text options:0 range:NSMakeRange(0, text.length)];
  if (found == nil) return;
  NSRange kind = [found rangeAtIndex:1];
  BOOL site = kind.location != NSNotFound && [[text substringWithRange:kind] isEqualToString:@"site"];
  NSString *page = [NSString stringWithFormat:@"%@://%@/%@#%@", kScheme, kHost, site ? @"site.html" : @"index.html", [text substringWithRange:[found rangeAtIndex:2]]];
  if (self.web == nil) {
    self.pending = page;
    return;
  }
  [self.web loadRequest:[NSURLRequest requestWithURL:[NSURL URLWithString:page]]];
  [self showWindow];
}

- (void)buildMenu {
  NSMenu *bar = [NSMenu new];
  NSMenu * (^add)(NSString *) = ^(NSString *title) {
    NSMenuItem *item = [bar addItemWithTitle:title action:nil keyEquivalent:@""];
    item.submenu = [[NSMenu alloc] initWithTitle:title];
    return item.submenu;
  };
  NSMenu *app = add(@"Holdfast");
  [app addItemWithTitle:@"Про Holdfast" action:@selector(orderFrontStandardAboutPanel:) keyEquivalent:@""];
  [app addItem:NSMenuItem.separatorItem];
  [app addItemWithTitle:@"Сховати Holdfast" action:@selector(hide:) keyEquivalent:@"h"];
  [app addItemWithTitle:@"Вийти з Holdfast" action:@selector(terminate:) keyEquivalent:@"q"];
  // Без цього меню у вікні не працюють ⌘C і ⌘V.
  NSMenu *edit = add(@"Редагування");
  [edit addItemWithTitle:@"Скасувати" action:@selector(undo:) keyEquivalent:@"z"];
  [edit addItemWithTitle:@"Повторити" action:@selector(redo:) keyEquivalent:@"Z"];
  [edit addItem:NSMenuItem.separatorItem];
  [edit addItemWithTitle:@"Вирізати" action:@selector(cut:) keyEquivalent:@"x"];
  [edit addItemWithTitle:@"Копіювати" action:@selector(copy:) keyEquivalent:@"c"];
  [edit addItemWithTitle:@"Вставити" action:@selector(paste:) keyEquivalent:@"v"];
  [edit addItemWithTitle:@"Вибрати все" action:@selector(selectAll:) keyEquivalent:@"a"];
  NSMenu *window = add(@"Вікно");
  [window addItemWithTitle:@"Згорнути" action:@selector(performMiniaturize:) keyEquivalent:@"m"];
  [window addItemWithTitle:@"Закрити" action:@selector(performClose:) keyEquivalent:@"w"];
  NSApp.mainMenu = bar;
  NSApp.windowsMenu = window;
}

// --- Сторінки ---

- (void)webView:(WKWebView *)web startURLSchemeTask:(id<WKURLSchemeTask>)task {
  NSURL *url = task.request.URL;
  NSString *name = url.path.length > 1 ? [url.path substringFromIndex:1] : @"index.html";
  NSCharacterSet *bad = [NSCharacterSet characterSetWithCharactersInString:@"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"].invertedSet;
  NSData *data = nil;
  if (isOwn(url) && [name rangeOfCharacterFromSet:bad].location == NSNotFound && ![name hasPrefix:@"."]) {
    data = [NSData dataWithContentsOfFile:[[NSBundle.mainBundle.resourcePath stringByAppendingPathComponent:@"web"] stringByAppendingPathComponent:name]];
  }
  NSString *type = @{@"html" : @"text/html; charset=utf-8", @"js" : @"text/javascript; charset=utf-8", @"css" : @"text/css; charset=utf-8",
                     @"svg" : @"image/svg+xml", @"txt" : @"text/plain; charset=utf-8"}[name.pathExtension] ?: @"application/octet-stream";
  NSDictionary *headers = @{@"Content-Type" : type, @"Content-Length" : @(data.length).stringValue, @"Cache-Control" : @"no-cache", @"X-Content-Type-Options" : @"nosniff"};
  [task didReceiveResponse:[[NSHTTPURLResponse alloc] initWithURL:url statusCode:data == nil ? 404 : 200 HTTPVersion:@"HTTP/1.1" headerFields:headers]];
  [task didReceiveData:data ?: NSData.data];
  [task didFinish];
}

- (void)webView:(WKWebView *)web stopURLSchemeTask:(id<WKURLSchemeTask>)task {
}

// GUI-3: головна рамка лишається в застосунку, а вкладена в мережу не йде.
- (void)webView:(WKWebView *)web decidePolicyForNavigationAction:(WKNavigationAction *)action decisionHandler:(void (^)(WKNavigationActionPolicy))decide {
  NSURL *url = action.request.URL;
  if (action.targetFrame == nil) {
    decide(WKNavigationActionPolicyAllow); // далі вирішує createWebView
  } else if (action.targetFrame.mainFrame) {
    BOOL own = isOwn(url);
    decide(own ? WKNavigationActionPolicyAllow : WKNavigationActionPolicyCancel);
    if (!own && action.sourceFrame.mainFrame && action.navigationType == WKNavigationTypeLinkActivated) openOutside(url);
  } else {
    BOOL local = [@[ @"about", @"blob" ] containsObject:url.scheme.lowercaseString];
    decide(local ? WKNavigationActionPolicyAllow : WKNavigationActionPolicyCancel);
  }
}

// Нових вікон немає: зовнішнє посилання відкриває звичайний браузер.
- (WKWebView *)webView:(WKWebView *)web createWebViewWithConfiguration:(WKWebViewConfiguration *)config forNavigationAction:(WKNavigationAction *)action windowFeatures:(WKWindowFeatures *)features {
  openOutside(action.request.URL);
  return nil;
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)web {
  [web reload];
}

- (void)webView:(WKWebView *)web runOpenPanelWithParameters:(WKOpenPanelParameters *)parameters initiatedByFrame:(WKFrameInfo *)frame completionHandler:(void (^)(NSArray<NSURL *> *))done {
  NSOpenPanel *panel = [NSOpenPanel openPanel];
  panel.canChooseDirectories = parameters.allowsDirectories;
  panel.canChooseFiles = !parameters.allowsDirectories;
  panel.allowsMultipleSelection = parameters.allowsMultipleSelection;
  [panel beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse answer) {
    done(answer == NSModalResponseOK ? panel.URLs : nil);
  }];
}

// --- Міст (GUI-3) ---

- (void)userContentController:(WKUserContentController *)controller didReceiveScriptMessage:(WKScriptMessage *)message replyHandler:(void (^)(id, NSString *))reply {
  WKFrameInfo *from = message.frameInfo;
  if (message.webView != self.web || !from.mainFrame || !isOwn(from.request.URL) || ![from.securityOrigin.protocol isEqualToString:kScheme] || ![from.securityOrigin.host isEqualToString:kHost]) {
#ifdef HOLDFAST_TEST
    self.stranger = from;
#endif
    reply(nil, @"forbidden");
    return;
  }
  NSDictionary *body = [message.body isKindOfClass:NSDictionary.class] ? message.body : nil;
  NSString *method = body[@"method"], *args = body[@"args"];
  if (![method isKindOfClass:NSString.class] || ![args isKindOfClass:NSString.class]) {
    reply(nil, @"bad request");
    return;
  }
  if ([method isEqualToString:@"copy"]) {
    NSDictionary *given = [NSJSONSerialization JSONObjectWithData:[args dataUsingEncoding:NSUTF8StringEncoding] options:0 error:nil];
    NSString *text = [given isKindOfClass:NSDictionary.class] ? given[@"text"] : nil;
    if ([text isKindOfClass:NSString.class]) {
      [NSPasteboard.generalPasteboard clearContents];
      [NSPasteboard.generalPasteboard setString:text forType:NSPasteboardTypeString];
    }
    reply(@"{\"value\":null}", nil);
    return;
  }
  dispatch_async(self.calls, ^{
    char *raw = hfCall((char *)method.UTF8String, (char *)args.UTF8String);
    NSString *answer = @(raw);
    free(raw);
    dispatch_async(dispatch_get_main_queue(), ^{
      reply(answer, nil);
    });
  });
}

#ifdef HOLDFAST_TEST
// Кожен рядок вводу це {"js": код, "frame": чи в чужій рамці} або {"clear": true}, {"shot": файл}, {"secret": true}.
- (void)serveTests {
  void (^say)(id, NSError *) = ^(id value, NSError *error) {
    NSDictionary *out = error != nil ? @{@"error" : error.userInfo[@"WKJavaScriptExceptionMessage"] ?: error.localizedDescription} : @{@"value" : value ?: NSNull.null};
    NSData *raw = [NSJSONSerialization dataWithJSONObject:out options:0 error:nil];
    printf("%s\n", [[NSString alloc] initWithData:raw encoding:NSUTF8StringEncoding].UTF8String);
    fflush(stdout);
  };
  dispatch_async(dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
    char *line = NULL;
    size_t capacity = 0;
    while (getline(&line, &capacity, stdin) > 0) {
      NSDictionary *ask = [NSJSONSerialization JSONObjectWithData:[@(line) dataUsingEncoding:NSUTF8StringEncoding] options:0 error:nil];
      dispatch_async(dispatch_get_main_queue(), ^{
        if (ask[@"clear"] != nil) {
          [self.web.configuration.websiteDataStore removeDataOfTypes:WKWebsiteDataStore.allWebsiteDataTypes modifiedSince:NSDate.distantPast completionHandler:^{ say(@YES, nil); }];
        } else if (ask[@"secret"] != nil) {
          // Іншій програмі, навіть security, Keychain цього запису без дозволу людини не віддасть.
          void *data = NULL;
          int size = 0;
          int status = hfSecretLoad(&data, &size);
          say(status == 0 ? [[NSString alloc] initWithBytes:data length:size encoding:NSUTF8StringEncoding] : nil, nil);
          free(data);
        } else if (ask[@"shot"] != nil) {
          [self.web takeSnapshotWithConfiguration:nil completionHandler:^(NSImage *image, NSError *error) {
            NSBitmapImageRep *bitmap = [NSBitmapImageRep imageRepWithData:image.TIFFRepresentation];
            [[bitmap representationUsingType:NSBitmapImageFileTypePNG properties:@{}] writeToFile:ask[@"shot"] atomically:YES];
            say(@YES, error);
          }];
        } else {
          BOOL frame = [ask[@"frame"] boolValue];
          if (frame && self.stranger == nil) {
            say(nil, nil);
            return;
          }
          [self.web callAsyncJavaScript:ask[@"js"] arguments:nil inFrame:frame ? self.stranger : nil inContentWorld:WKContentWorld.pageWorld completionHandler:say];
        }
      });
    }
    dispatch_async(dispatch_get_main_queue(), ^{ [NSApp terminate:nil]; });
  });
}
#endif

@end

void hfRun(void) {
  @autoreleasepool {
    NSApplication *app = NSApplication.sharedApplication;
    app.activationPolicy = NSApplicationActivationPolicyRegular;
    if (shell == nil) shell = [Shell new];
    app.delegate = shell;
    [app run];
  }
}

char *hfBundleID(void) {
  @autoreleasepool {
    return strdup((NSBundle.mainBundle.bundleIdentifier ?: @"com.github.kolyasotnichenko.holdfast.app").UTF8String);
  }
}

// GUI-6: доки ділимося, застосунок запускається разом із комп'ютером, а система не гальмує його у фоні.
void hfSetSharing(bool on) {
  dispatch_async(dispatch_get_main_queue(), ^{
    shell.sharing = on;
    if (on && shell.awake == nil) {
      shell.awake = [NSProcessInfo.processInfo beginActivityWithOptions:NSActivityUserInitiatedAllowingIdleSystemSleep reason:@"Holdfast"];
    } else if (!on && shell.awake != nil) {
      [NSProcessInfo.processInfo endActivity:shell.awake];
      shell.awake = nil;
    }
    SMAppService *service = SMAppService.mainAppService;
    BOOL registered = service.status == SMAppServiceStatusEnabled;
    NSError *error = nil;
    if (on && !registered) [service registerAndReturnError:&error];
    if (!on && registered) [service unregisterAndReturnError:&error];
    if (error != nil) NSLog(@"login item: %@", error);
  });
}

// --- Keychain (GUI-2) ---

static NSMutableDictionary *secret(void) {
  return [@{(__bridge id)kSecClass : (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService : NSBundle.mainBundle.bundleIdentifier ?: @"com.github.kolyasotnichenko.holdfast.app",
            (__bridge id)kSecAttrAccount : @"keys"} mutableCopy];
}

int hfSecretLoad(void **data, int *size) {
  @autoreleasepool {
    NSMutableDictionary *query = secret();
    query[(__bridge id)kSecReturnData] = @YES;
    CFTypeRef found = NULL;
    OSStatus status = SecItemCopyMatching((__bridge CFDictionaryRef)query, &found);
    if (status != errSecSuccess) return status;
    NSData *raw = CFBridgingRelease(found);
    *size = (int)raw.length;
    *data = malloc(raw.length + 1);
    memcpy(*data, raw.bytes, raw.length);
    return 0;
  }
}

int hfSecretSave(const void *data, int size) {
  @autoreleasepool {
    NSDictionary *value = @{(__bridge id)kSecValueData : [NSData dataWithBytes:data length:size]};
    OSStatus status = SecItemUpdate((__bridge CFDictionaryRef)secret(), (__bridge CFDictionaryRef)value);
    if (status != errSecItemNotFound) return status;
    NSMutableDictionary *item = secret();
    [item addEntriesFromDictionary:value];
    item[(__bridge id)kSecAttrLabel] = @"Holdfast";
    return SecItemAdd((__bridge CFDictionaryRef)item, NULL);
  }
}
