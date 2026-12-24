import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

// Run the production controller with two blocking connections, a manual main
// queue and a synchronous service. No Android SDK, account or network needed.
test("Android routes alerts per computer and cancels stale and disabled readers", t => {
  const source = readFileSync(new URL("src/io/github/leexeo/cage/mobile/TaskMonitor.java", import.meta.url), "utf8")
    .replace(/^package .*|^import (?:android|cagemobile)\..*/gm, "");
  const dir = mkdtempSync(join(tmpdir(), "task-alerts-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "Probe.java"), `import java.util.*;
import java.util.concurrent.*;
${source}
class System { static long now = 10; static long currentTimeMillis() { return now; } }
class Looper { static Looper getMainLooper() { return new Looper(); } }
class Handler {
    static final BlockingQueue<Runnable> ui = new LinkedBlockingQueue<>();
    Handler(Looper looper) {}
    void post(Runnable callback) { ui.add(callback); }
    static void dispatch() throws Exception { ui.poll(3, TimeUnit.SECONDS).run(); }
}
class NotificationMonitorService {
    static TaskMonitor current;
    static boolean owns(TaskMonitor m) { return m == current; }
    static void start(TaskMonitor m) { current = m; m.started(); }
    static void stop(TaskMonitor m) { if (owns(m)) { current = null; m.stopped(); } }
}
class TaskNotifications {
    boolean enabled;
    boolean enabled() { return enabled; }
    void setEnabled(boolean value) { enabled = value; }
    Map<String, String> posted = new HashMap<>();
    boolean canMonitor() { return enabled; }
    void clear(String key, String kind) { posted.remove(key); }
    void clearSession(String key, String session) { posted.remove(key, session); }
    void post(String key, String kind, String session, String status) { posted.put(key, session); }
}
class Client {
    int suspended;
    Notifications reader;
    void suspend() { suspended++; }
    NotificationBatch resumed;
    Notifications notifications(NotificationBatch previous) {
        resumed = previous;
        return reader = new Notifications();
    }
}
class NotificationBatch {
    interface Listener { void onTask(String kind, String session, String status, long when); }
    final String value;
    final long when;
    NotificationBatch(String value, long when) { this.value = value; this.when = when; }
    long getStatus() {
        if (value.equals("old-server")) return 404;
        if (value.equals("locked")) return 423;
        return 200;
    }
    void deliver(Listener listener) {
        if (value.startsWith("done:")) listener.onTask("turn_completed", value.substring(5), "completed", when);
        else listener.onTask("approval_requested", value, "", when);
    }
}
class Notifications {
    final BlockingQueue<NotificationBatch> replies = new LinkedBlockingQueue<>();
    boolean closed;
    void close() { closed = true; }
    NotificationBatch poll() throws Exception {
        NotificationBatch batch = replies.take();
        if (batch.value.equals("unreachable")) throw new java.io.IOException();
        return batch;
    }
    void enqueue(String session) { replies.add(new NotificationBatch(session, 0)); }
    void send(String session) throws Exception { send(session, 0); }
    void send(String session, long when) throws Exception {
        replies.add(new NotificationBatch(session, when));
        Handler.dispatch();
    }
}
public class Probe {
    public static void main(String[] args) throws Exception {
        TaskNotifications alerts = new TaskNotifications();
        TaskMonitor monitor = new TaskMonitor(alerts, Runnable::run);
        try {
            Client a = new Client(), b = new Client(), other = new Client();
            Map<String, Client> clients = new HashMap<>();
            clients.put("A", a);
            clients.put("B", b);
            monitor.sync(clients, "A");
            assert a.reader == null && b.reader == null;
            monitor.setEnabled(true);
            a.reader.send("foreground");
            b.reader.send("other");
            assert alerts.posted.size() == 1 && "other".equals(alerts.posted.get("B"));
            monitor.pause();
            a.reader.send("going-home");
            assert "going-home".equals(alerts.posted.get("A"));
            // Reopen from the launcher, leaving the pending approval in the shade.
            monitor.sync(clients, "A");
            a.reader.send("done:unrelated");
            assert "going-home".equals(alerts.posted.get("A"));
            a.reader.send("done:going-home");
            assert !alerts.posted.containsKey("A") && "other".equals(alerts.posted.get("B"));
            monitor.pause();
            System.now = 20;
            monitor.setBackground(true);
            System.now = 30;
            monitor.setBackground(false);
            monitor.sync(clients, "A");
            System.now = 40;
            monitor.sync(clients, "A"); // A refresh is not another resume.
            a.reader.send("done:late", 25);
            assert "late".equals(alerts.posted.get("A"));
            a.reader.send("done:late", 31);
            assert !alerts.posted.containsKey("A");
            // A delayed foreground task stays silent after Home, too.
            System.now = 45;
            monitor.pause();
            a.reader.send("done:foreground", 42);
            assert !alerts.posted.containsKey("A");
            monitor.sync(clients, "A");
            a.reader.send("done:older", 22); // two transitions in flight
            assert "older".equals(alerts.posted.get("A"));
            // The OS stopped just the service, with one undelivered read.
            a.reader.enqueue("unhandled");
            Runnable retired = Handler.ui.poll(3, TimeUnit.SECONDS);
            NotificationMonitorService.stop(monitor);
            monitor.sync(clients, "A");
            retired.run();
            assert a.resumed != null && "done:older".equals(a.resumed.value);
            assert "older".equals(alerts.posted.get("A"));
            a.reader.send("locked");
            NotificationMonitorService.stop(monitor);
            monitor.sync(clients, "A");
            assert a.resumed == null && !alerts.posted.containsKey("A");
            monitor.pause();
            a.reader.send("before-disconnect");
            assert "before-disconnect".equals(alerts.posted.get("A"));
            a.reader.enqueue("unreachable");
            Handler.dispatch();
            assert !alerts.posted.containsKey("A") && monitor.keeping("A");
            b.reader.enqueue("obsolete");
            Runnable delayed = Handler.ui.poll(3, TimeUnit.SECONDS);
            clients.put("B", other);
            monitor.sync(clients, null);
            delayed.run();
            assert b.reader.closed && !alerts.posted.containsKey("B");
            monitor.setBackground(true);
            other.reader.enqueue("old-server");
            while (monitor.keeping("B")) Handler.dispatch();
            assert other.suspended == 1 && other.reader.closed;
            assert monitor.keeping("A") && !a.reader.closed;
            assert monitor.hasUnsupportedHost();
            monitor.setEnabled(false);
            assert a.reader.closed && a.suspended == 1 && other.suspended == 1;
            assert !monitor.keeping("A") && !NotificationMonitorService.owns(monitor);
            monitor.setBackground(false);
            monitor.setEnabled(true);
            assert !monitor.hasUnsupportedHost() && monitor.keeping("B");
            assert a.resumed == null && other.resumed == null;
            other.reader.send("updated");
            assert "updated".equals(alerts.posted.get("B"));
        } finally { monitor.close(); }
    }
}`);
  const run = (cmd, ...args) => execFileSync(cmd, args, { cwd: dir, timeout: 15000, stdio: "pipe" });
  run("javac", "--release", "8", "-encoding", "UTF-8", "Probe.java");
  run("java", "-ea", "Probe");
});
