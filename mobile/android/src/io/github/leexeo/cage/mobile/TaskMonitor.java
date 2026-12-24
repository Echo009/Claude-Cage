package io.github.leexeo.cage.mobile;

import android.os.Handler;
import android.os.Looper;
import cagemobile.Client;
import cagemobile.NotificationBatch;
import cagemobile.Notifications;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.TreeMap;
import java.util.concurrent.Executor;

// The activity and service share one controller on the main thread. Only the
// blocking read runs in a worker. Replacing a connection retires its reader
// before any delayed callbacks can deliver an alert for the previous pairing.
final class TaskMonitor {
    final TaskNotifications alerts;
    private final Executor lifecycle;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final Map<String, Host> hosts = new HashMap<>();
    private boolean background, running;

    TaskMonitor(TaskNotifications alerts, Executor lifecycle) {
        this.alerts = alerts;
        this.lifecycle = lifecycle;
    }

    void sync(Map<String, Client> clients, String visibleHost) {
        for (String key : new HashSet<>(hosts.keySet())) {
            if (clients.get(key) != hosts.get(key).client) {
                hosts.remove(key).stop();
                alerts.clear(key, null);
            }
        }
        for (Map.Entry<String, Client> entry : clients.entrySet()) {
            if (!hosts.containsKey(entry.getKey())) hosts.put(entry.getKey(), new Host(entry.getKey(), entry.getValue()));
        }
        for (Host host : hosts.values()) host.setVisible(host.key.equals(visibleHost));
        update();
    }

    // A task may finish during the Home transition, before onStop runs.
    void pause() {
        for (Host host : hosts.values()) host.setVisible(false);
    }

    void setBackground(boolean background) {
        this.background = background;
        if (background) pause();
    }

    boolean keeping(String key) {
        Host host = hosts.get(key);
        return host != null && !host.unsupported && NotificationMonitorService.owns(this) && alerts.canMonitor();
    }

    boolean hasUnsupportedHost() {
        for (Host host : hosts.values()) if (host.unsupported) return true;
        return false;
    }

    void setEnabled(boolean enabled) {
        // An explicit re-enable can pick up a computer updated in place.
        if (enabled && !alerts.enabled()) {
            for (Host host : hosts.values()) host.unsupported = false;
        }
        alerts.setEnabled(enabled);
        update();
    }

    void update() {
        boolean supported = false;
        for (Host host : hosts.values()) if (!host.unsupported) supported = true;
        if (!supported || !alerts.canMonitor()) {
            for (Host host : hosts.values()) host.forget();
            NotificationMonitorService.stop(this);
        } else if (running) {
            for (Host host : hosts.values()) host.start();
        } else if (!background) {
            NotificationMonitorService.start(this);
        }
    }

    void started() {
        running = true;
        update();
    }

    void stopped() {
        running = false;
        for (Host host : hosts.values()) {
            host.stop();
            if (background && !host.unsupported) lifecycle.execute(host.client::suspend);
        }
    }

    void close() {
        NotificationMonitorService.stop(this);
        hosts.clear();
    }

    private final class Host {
        final String key;
        final Client client;
        boolean unsupported;
        private boolean visible;
        private final TreeMap<Long, Boolean> visibility = new TreeMap<>();
        private NotificationBatch delivered;
        volatile Notifications reader;
        Thread worker;

        Host(String key, Client client) {
            this.key = key;
            this.client = client;
        }

        void setVisible(boolean value) {
            if (visible == value) return;
            visible = value;
            // A reply can span several foreground/background transitions.
            // Keep a bounded timeline only for the life of this connection.
            visibility.put(System.currentTimeMillis(), value);
            if (visibility.size() > 128) visibility.pollFirstEntry();
        }

        private boolean visibleAt(long time) {
            Map.Entry<Long, Boolean> state = visibility.floorEntry(time);
            return state != null ? state.getValue() : visible;
        }

        void forget() {
            delivered = null;
            visibility.clear();
        }

        void start() {
            if (unsupported) return;
            if (visibility.isEmpty()) visibility.put(System.currentTimeMillis(), visible);
            if (reader != null) return;
            Notifications current = client.notifications(delivered);
            reader = current;
            worker = new Thread(() -> poll(current), "task-notifications");
            worker.start();
        }

        void stop() {
            if (reader == null) return;
            reader.close();
            reader = null;
            worker.interrupt();
            worker = null;
        }

        private void poll(Notifications current) {
            long retry = 2000;
            while (reader == current && !Thread.currentThread().isInterrupted()) {
                NotificationBatch response;
                try {
                    response = current.poll();
                } catch (Exception offline) {
                    response = null;
                }
                if (reader != current) return;
                final NotificationBatch batch = response;
                final int code = batch == null ? 0 : (int) batch.getStatus();
                main.post(() -> {
                    if (reader != current) return;
                    if (code == 200) {
                        batch.deliver((kind, session, result, when) -> {
                            if (visibleAt(when)) alerts.clearSession(key, session);
                            else alerts.post(key, kind, session, result);
                        });
                        delivered = batch;
                    } else if (code == 401 || code == 403 || code == 404 || code == 423) {
                        forget();
                    }
                    // Removing a paired phone can close its transport before
                    // a rejection arrives. Retire old taps on lost contact,
                    // but allow a temporary network outage to recover.
                    if (code != 200) alerts.clear(key, null);
                    if (code == 401 || code == 403 || code == 404) {
                        unsupported = true;
                        stop();
                        if (background) lifecycle.execute(client::suspend);
                    }
                    update();
                });
                if (code == 401 || code == 403 || code == 404) return;
                if (code == 200) {
                    retry = 2000;
                    continue;
                }
                try { Thread.sleep(code == 423 ? 15000 : retry); }
                catch (InterruptedException stopped) { return; }
                retry = Math.min(30000, retry * 2);
            }
        }
    }
}
