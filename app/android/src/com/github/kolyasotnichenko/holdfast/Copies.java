package com.github.kolyasotnichenko.holdfast;

import android.app.job.JobInfo;
import android.app.job.JobScheduler;
import android.content.ComponentName;
import android.content.Context;
import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.security.SecureRandom;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

/**
 * Копії чатів і сайтів людини (GUI-11…GUI-14): згода, план для помічника і сам помічник, програма
 * holdfast-copies. Доки людина не погодилася, теки немає, а роботу не заплановано.
 */
final class Copies {
  private static final int PERIODIC = 1;
  private static final int NOW = 2;
  private static final long EVERY = 15 * 60_000L;
  /** Стільки лишаємо вільним (GUI-13). */
  private static final long RESERVE = 2_000_000_000L;
  private static final long MAX_LIMIT = 250_000_000L;

  /** Один на весь застосунок: вікно й робота планувальника живуть в одному процесі. */
  private static final Object LOCK = new Object();
  private static Process process;

  private final Context context;
  private final File dir;
  private final File program;

  Copies(Context context) {
    this.context = context;
    dir = new File(context.getNoBackupFilesDir(), "copies");
    // Android дозволяє запускати програми лише з теки бібліотек застосунку.
    program = new File(context.getApplicationInfo().nativeLibraryDir, "libholdfast.so");
  }

  JSONObject status() throws IOException, JSONException {
    synchronized (LOCK) {
      JSONObject plan = read("plan");
      JSONObject last = read("status");
      JSONObject s = new JSONObject().put("supported", program.exists()).put("on", plan != null)
          .put("limit", plan == null ? 0 : plan.getLong("limit")).put("seed", plan == null ? "" : plan.getString("seed"))
          .put("running", process != null).put("at", last == null ? 0 : last.getLong("at"))
          .put("bytes", last == null ? 0 : last.optLong("bytes"))
          .put("spaces", last == null || last.isNull("spaces") ? new JSONArray() : last.getJSONArray("spaces"));
      if (last != null && last.has("error")) s.put("error", last.getString("error"));
      return s;
    }
  }

  JSONObject turnOn(long limit) throws IOException, JSONException, Refused {
    synchronized (LOCK) {
      if (!program.exists() || limit <= 0 || limit > MAX_LIMIT) throw new Refused("bad_request", "bad request");
      if (context.getNoBackupFilesDir().getUsableSpace() < limit + RESERVE) throw new Refused("no_disk", "not enough free disk space");
      if (read("plan") == null) {
        if (!dir.isDirectory() && !dir.mkdir()) throw new IOException("cannot create the folder");
        write("plan", new JSONObject().put("seed", Keys.seed()).put("limit", limit).put("spaces", new JSONArray()));
      }
      schedule(PERIODIC);
      return status();
    }
  }

  JSONObject plan(JSONArray spaces) throws IOException, JSONException {
    synchronized (LOCK) {
      JSONObject plan = read("plan");
      if (plan == null) return status(); // уже вимкнено
      if (!plan.getJSONArray("spaces").toString().equals(spaces.toString())) {
        boolean more = hasNew(plan.getJSONArray("spaces"), spaces);
        write("plan", plan.put("spaces", spaces));
        if (more) {
          kill(); // помічник працює за старим планом, нова робота візьме цей
          schedule(NOW);
        }
      }
      // Після оновлення застосунку або примусової зупинки Android міг забути роботу.
      if (context.getSystemService(JobScheduler.class).getPendingJob(PERIODIC) == null) schedule(PERIODIC);
      return status();
    }
  }

  JSONObject turnOff() throws IOException, JSONException {
    context.getSystemService(JobScheduler.class).cancelAll();
    synchronized (LOCK) {
      kill();
      delete(dir);
      return status();
    }
  }

  /** Сам лише новий порядок не причина запускати помічника поза розкладом. */
  private static boolean hasNew(JSONArray old, JSONArray spaces) throws JSONException {
    Set<String> known = new HashSet<>();
    for (int i = 0; i < old.length(); i++) known.add(old.getString(i));
    for (int i = 0; i < spaces.length(); i++) if (!known.contains(spaces.getString(i))) return true;
    return false;
  }

  private void schedule(int id) {
    JobInfo.Builder job = new JobInfo.Builder(id, new ComponentName(context, CopiesService.class))
        .setRequiresCharging(true).setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED).setPersisted(true);
    if (id == PERIODIC) job.setPeriodic(EVERY);
    if (context.getSystemService(JobScheduler.class).schedule(job.build()) != JobScheduler.RESULT_SUCCESS) {
      throw new IllegalStateException("the system does not accept the job");
    }
  }

  /** Запускає помічника. null, якщо він уже працює або запускати нема чого. */
  Process start() throws IOException, JSONException {
    synchronized (LOCK) {
      JSONObject plan = read("plan");
      if (process != null || plan == null || plan.getJSONArray("spaces").length() == 0) return null;
      if (dir.getUsableSpace() < RESERVE) {
        fail("no_disk");
        return null;
      }
      Process p = new ProcessBuilder(program.getPath(), "-dir", new File(dir, "data").getPath()).start();
      process = p;
      // Потік не закриваємо: коли застосунок зникне, помічник побачить кінець і зупиниться.
      OutputStream in = p.getOutputStream();
      try {
        in.write((plan + "\n").getBytes(StandardCharsets.UTF_8));
        in.flush();
      } catch (IOException e) {
        // Програма вже зупинилася. Чому, скаже follow.
      }
      return p;
    }
  }

  /** Читає стан, доки програма працює. Повертається, коли вона зупинилася. */
  void follow(Process p) throws IOException, InterruptedException, JSONException {
    String[] trouble = {""};
    Thread errors = new Thread(() -> {
      try (BufferedReader r = reader(p.getErrorStream())) {
        for (String line; (line = r.readLine()) != null;) {
          android.util.Log.i("holdfast-copies", line);
          trouble[0] = line;
        }
      } catch (IOException e) {
        // Програму зупинено.
      }
    });
    errors.start();
    try (BufferedReader out = reader(p.getInputStream())) {
      for (String line; (line = out.readLine()) != null;) {
        synchronized (LOCK) {
          if (process == p) write("status", new JSONObject(line).put("at", System.currentTimeMillis()));
        }
      }
    } catch (IOException e) {
      // Програму зупинено.
    }
    int code = p.waitFor();
    errors.join();
    synchronized (LOCK) {
      if (process != p) return; // зупинили навмисно
      process = null;
      if (code != 0) fail(trouble[0].isEmpty() ? "exit " + code : trouble[0]);
    }
  }

  /** Зарядка чи Wi-Fi зникли. База переживає таку зупинку (STORE-2). */
  void stop() {
    synchronized (LOCK) { kill(); }
  }

  private static void kill() {
    Process p = process;
    process = null;
    if (p == null) return;
    p.destroyForcibly();
    try {
      p.waitFor(5, TimeUnit.SECONDS);
    } catch (InterruptedException e) {
      Thread.currentThread().interrupt();
    }
  }

  private void fail(String error) throws IOException, JSONException {
    JSONObject last = read("status");
    write("status", (last == null ? new JSONObject().put("at", 0) : last).put("error", error));
  }

  private static BufferedReader reader(java.io.InputStream in) { return new BufferedReader(new InputStreamReader(in, StandardCharsets.UTF_8)); }

  private JSONObject read(String name) throws IOException, JSONException {
    File file = new File(dir, name);
    return file.exists() ? new JSONObject(new String(Files.readAllBytes(file.toPath()), StandardCharsets.UTF_8)) : null;
  }

  private void write(String name, JSONObject value) throws IOException {
    File temp = new File(dir, name + ".tmp");
    try (FileOutputStream out = new FileOutputStream(temp)) {
      out.write(value.toString().getBytes(StandardCharsets.UTF_8));
      out.getFD().sync();
    }
    if (!temp.renameTo(new File(dir, name))) throw new IOException("cannot save " + name);
  }

  private static void delete(File file) throws IOException {
    File[] inside = file.listFiles();
    if (inside != null) for (File f : inside) delete(f);
    if (!file.delete() && file.exists()) throw new IOException("cannot delete " + file.getName());
  }

  /** Відмова з кодом, який сторінка перекладає людині. */
  static final class Refused extends Exception {
    final String code;

    Refused(String code, String message) {
      super(message);
      this.code = code;
    }
  }
}
