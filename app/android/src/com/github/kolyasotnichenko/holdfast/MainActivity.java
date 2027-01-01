package com.github.kolyasotnichenko.holdfast;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Intent;
import android.content.pm.ApplicationInfo;
import android.net.Uri;
import android.os.Bundle;
import android.os.Message;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebMessage;
import android.webkit.WebMessagePort;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import org.json.JSONException;
import org.json.JSONObject;

/** Вікно із сторінками Holdfast, які лежать у самому застосунку (розділ 20 SPEC). */
public final class MainActivity extends Activity {
  /** Домену .invalid не існує (RFC 2606): усе за цією адресою віддаємо самі. */
  private static final String HOST = "holdfast.invalid";
  private static final String ORIGIN = "https://" + HOST;
  /** Єдиний файл з інтернету (GUI-1). */
  private static final String START = "https://kolyasotnichenko.github.io/holdfast/start.txt";
  private static final Map<String, String> TYPES = Map.of("html", "text/html", "js", "text/javascript", "css", "text/css",
      "svg", "image/svg+xml", "txt", "text/plain");
  private static final Pattern LINK = Pattern.compile("(site\\.html|//site/?)?#((?:hfspace1|hfinvite1)\\.[A-Za-z0-9_\\-]+[^\\s\"<>]*)");
  private static final int PICK = 1;

  private WebView web;
  private Keys keys;
  private ValueCallback<Uri[]> picking;
  /** Без посилання порт зібрав би збирач сміття. */
  private final List<WebMessagePort> ports = new ArrayList<>();

  @Override protected void onCreate(Bundle saved) {
    super.onCreate(saved);
    keys = new Keys(getNoBackupFilesDir());
    WebView.setWebContentsDebuggingEnabled((getApplicationInfo().flags & ApplicationInfo.FLAG_DEBUGGABLE) != 0);
    web = new WebView(this);
    WebSettings s = web.getSettings();
    s.setJavaScriptEnabled(true);
    s.setDomStorageEnabled(true);
    s.setAllowFileAccess(false);
    s.setAllowContentAccess(false);
    s.setGeolocationEnabled(false);
    s.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
    // Нове вікно просить лише чужий сайт. Інакше воно відкрилося б замість застосунку (GUI-3).
    s.setSupportMultipleWindows(true);
    s.setJavaScriptCanOpenWindowsAutomatically(false);
    web.setWebViewClient(new Pages());
    web.setWebChromeClient(new Chrome());
    setContentView(web);
    // Android міг закрити вікно й відкрити знову: тоді повертаємося туди, де людина була.
    String url = saved == null ? null : saved.getString("url");
    if (url == null || !isOwn(Uri.parse(url))) {
      String link = pageOf(getIntent());
      url = ORIGIN + (link == null ? "/index.html" : link);
    }
    web.loadUrl(url);
  }

  @Override protected void onSaveInstanceState(Bundle state) {
    super.onSaveInstanceState(state);
    state.putString("url", web.getUrl());
  }

  @Override protected void onNewIntent(Intent intent) {
    super.onNewIntent(intent);
    String link = pageOf(intent);
    if (link != null) web.loadUrl(ORIGIN + link);
  }

  /** Сторінка застосунку для посилання, з яким його відкрили (GUI-4), або null. */
  private static String pageOf(Intent intent) {
    if ((intent.getFlags() & Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) != 0) return null;
    String text = Intent.ACTION_SEND.equals(intent.getAction()) ? intent.getStringExtra(Intent.EXTRA_TEXT) : intent.getDataString();
    if (text == null) return null;
    Matcher m = LINK.matcher(text);
    return m.find() ? (m.group(1) == null ? "/index.html#" : "/site.html#") + m.group(2) : null;
  }

  /** «Назад» спершу повертає на попередній екран сторінки. */
  @Override public void onBackPressed() {
    web.evaluateJavascript("(() => { const b = document.querySelector('#app .back'); b?.click(); return b !== null })()", done -> {
      if ("true".equals(done)) return;
      if (web.canGoBack()) web.goBack();
      else moveTaskToBack(true);
    });
  }

  @Override protected void onDestroy() {
    web.destroy();
    super.onDestroy();
  }

  private static boolean isOwn(Uri url) { return "https".equals(url.getScheme()) && HOST.equals(url.getAuthority()); }

  private void openOutside(Uri url) {
    if (!"https".equals(url.getScheme()) && !"http".equals(url.getScheme())) return;
    try {
      startActivity(new Intent(Intent.ACTION_VIEW, url).addCategory(Intent.CATEGORY_BROWSABLE));
    } catch (ActivityNotFoundException e) {
      // Браузера немає: відкрити нічим.
    }
  }

  private final class Pages extends WebViewClient {
    @Override public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
      if (isOwn(request.getUrl()) && request.isForMainFrame()) return false;
      if (request.isForMainFrame() && request.hasGesture()) openOutside(request.getUrl());
      return true;
    }

    /** Мережею не ходить жоден запит, крім START. Те саме стосується запитів чужого сайту. */
    @Override public WebResourceResponse shouldInterceptRequest(WebView view, WebResourceRequest request) {
      Uri url = request.getUrl();
      if (START.equals(url.toString())) return null;
      String path = url.getPath();
      if (isOwn(url) && path != null) {
        String name = path.equals("/") ? "index.html" : path.substring(1);
        try {
          if (name.matches("[A-Za-z0-9_-]+(\\.[a-z0-9]+)+")) {
            String type = TYPES.getOrDefault(name.substring(name.lastIndexOf('.') + 1), "application/octet-stream");
            return new WebResourceResponse(type, type.startsWith("text/") ? "utf-8" : null, 200, "OK",
                Map.of("Cache-Control", "no-cache", "X-Content-Type-Options", "nosniff"), getAssets().open("web/" + name));
          }
        } catch (IOException e) {
          // Такого файлу немає.
        }
      }
      return new WebResourceResponse("text/plain", "utf-8", 404, "Not Found", Map.of(), new ByteArrayInputStream(new byte[0]));
    }

    /** Android забрав пам'ять у сторінки. Без цього він закрив би весь застосунок. */
    @Override public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
      recreate();
      return true;
    }

    @Override public void onPageFinished(WebView view, String url) {
      if (isOwn(Uri.parse(url))) connect();
    }
  }

  private final class Chrome extends WebChromeClient {
    /** Адресу нового вікна Android каже лише самому вікну, тому на мить створюємо порожнє. */
    @Override public boolean onCreateWindow(WebView view, boolean isDialog, boolean isUserGesture, Message result) {
      if (!isUserGesture) return false;
      WebView empty = new WebView(MainActivity.this);
      empty.setWebViewClient(new WebViewClient() {
        @Override public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest request) {
          openOutside(request.getUrl());
          v.post(v::destroy);
          return true;
        }
      });
      ((WebView.WebViewTransport) result.obj).setWebView(empty);
      result.sendToTarget();
      return true;
    }

    @Override public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> done, FileChooserParams params) {
      if (picking != null) picking.onReceiveValue(null);
      picking = done;
      Intent intent = new Intent(Intent.ACTION_GET_CONTENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*")
          .putExtra(Intent.EXTRA_ALLOW_MULTIPLE, params.getMode() != FileChooserParams.MODE_OPEN);
      try {
        startActivityForResult(intent, PICK);
      } catch (ActivityNotFoundException e) {
        picking = null;
        return false;
      }
      return true;
    }
  }

  @Override protected void onActivityResult(int request, int result, Intent data) {
    if (request != PICK || picking == null) return;
    List<Uri> uris = new ArrayList<>();
    if (result == RESULT_OK && data != null) {
      ClipData many = data.getClipData();
      if (many != null) for (int i = 0; i < many.getItemCount(); i++) uris.add(many.getItemAt(i).getUri());
      else if (data.getData() != null) uris.add(data.getData());
    }
    // Лише те, що вибрала людина. Адреса file:// від чужої програми могла б вести до наших файлів.
    uris.removeIf(u -> !"content".equals(u.getScheme()));
    picking.onReceiveValue(uris.isEmpty() ? null : uris.toArray(new Uri[0]));
    picking = null;
  }

  // --- Міст (GUI-3) ---

  /**
   * Дає порт лише головній рамці з нашою адресою: так працює postWebMessage. Чужий сайт живе у
   * вкладеній рамці без адреси й цього повідомлення не бачить.
   */
  private void connect() {
    WebMessagePort[] pair = web.createWebMessageChannel();
    pair[0].setWebMessageCallback(new WebMessagePort.WebMessageCallback() {
      @Override public void onMessage(WebMessagePort port, WebMessage message) { answer(port, message.getData()); }
    });
    ports.add(pair[0]);
    if (ports.size() > 32) ports.remove(0).close();
    web.postWebMessage(new WebMessage("", new WebMessagePort[] {pair[1]}), Uri.parse(ORIGIN));
  }

  private void answer(WebMessagePort port, String request) {
    try {
      JSONObject ask = new JSONObject(request);
      JSONObject args = new JSONObject(ask.getString("args"));
      port.postMessage(new WebMessage(new JSONObject().put("id", ask.getInt("id"))
          .put("answer", perform(ask.getString("method"), args).toString()).toString()));
    } catch (JSONException e) {
      // Такого наша сторінка не надсилає.
    }
  }

  private JSONObject copies(String method, JSONObject args) throws JSONException {
    Copies copies = new Copies(this);
    try {
      return new JSONObject().put("value", method.equals("copies.on") ? copies.turnOn(args.getLong("limit"))
          : method.equals("copies.plan") ? copies.plan(args.getJSONArray("spaces"))
          : method.equals("copies.off") ? copies.turnOff() : copies.status());
    } catch (Copies.Refused e) {
      return new JSONObject().put("error", e.getMessage()).put("code", e.code);
    } catch (Exception e) {
      return new JSONObject().put("error", String.valueOf(e)).put("code", "error");
    }
  }

  private JSONObject perform(String method, JSONObject args) throws JSONException {
    switch (method) {
      case "seeds":
        try {
          return new JSONObject().put("value", keys.load());
        } catch (Exception e) {
          return new JSONObject().put("error", "the system key store does not give the keys: " + e).put("code", "keys");
        }
      case "copy":
        getSystemService(ClipboardManager.class).setPrimaryClip(ClipData.newPlainText("Holdfast", args.getString("text")));
        return new JSONObject().put("value", JSONObject.NULL);
      case "share":
        startActivity(Intent.createChooser(new Intent(Intent.ACTION_SEND).setType("text/plain")
            .putExtra(Intent.EXTRA_TEXT, args.getString("text")), null));
        return new JSONObject().put("value", JSONObject.NULL);
      case "copies.status":
      case "copies.on":
      case "copies.plan":
      case "copies.off":
        return copies(method, args);
      default:
        return new JSONObject().put("error", "unknown method").put("code", "bad_request");
    }
  }
}
