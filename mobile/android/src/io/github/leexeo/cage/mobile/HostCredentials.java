package io.github.leexeo.cage.mobile;

import android.content.SharedPreferences;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import android.util.Base64;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import org.json.JSONObject;
import java.security.MessageDigest;
import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

// The public address and verified fingerprint also authenticate the ciphertext.
// Keep the AES key separate from the P-256 device identity so forgetting a host
// leaves the device fingerprint intact.
final class HostCredentials {
    private static final String ALIAS = "cage-mobile-saved-host-aes-v1";
    private static final String SEALED = "sealed-lookup-v1";
    // Only public host metadata is indexed. Reconnecting still requires the
    // separately sealed lookup credential for this exact relay and pin.
    private static final String LABEL = "computer-name-";
    static final class NamedHost {
        final String relay, pin, name;
        NamedHost(String relay, String pin, String name) {
            this.relay = relay; this.pin = pin; this.name = name;
        }
    }
    private final SharedPreferences prefs;
    HostCredentials(SharedPreferences prefs) { this.prefs = prefs; }
    boolean saved() { return prefs.contains(SEALED); }
    synchronized boolean saved(String relay, String pin) {
        if (relay == null || pin == null) return false;
        if (matches(relay, pin)) return prefs.contains(SEALED);
        try { return prefs.contains(entry(relay, pin)); }
        catch (Exception e) { return false; }
    }
    boolean matches(String relay, String pin) { return relay.equals(prefs.getString("relay", "")) && pin.equals(prefs.getString("pin", "")); }
    private static String entry(String relay, String pin) throws Exception {
        byte[] digest = MessageDigest.getInstance("SHA-256").digest(context(relay, pin));
        return "host-lookup-v2-" + Base64.encodeToString(digest, Base64.NO_WRAP | Base64.URL_SAFE);
    }

    synchronized void rememberName(String relay, String pin, String name) {
        if (!saved(relay, pin)) return;
        try {
            String key = LABEL + entry(relay, pin);
            String value = new JSONObject().put("relay", relay).put("pin", pin).put("name", name).toString();
            if (!value.equals(prefs.getString(key, null))) prefs.edit().putString(key, value).apply();
        } catch (Exception ignored) { /* A missing label must not affect enrollment. */ }
    }
    synchronized List<NamedHost> namedHosts() {
        List<NamedHost> hosts = new ArrayList<>();
        for (Map.Entry<String, ?> item : prefs.getAll().entrySet()) {
            if (!item.getKey().startsWith(LABEL) || !(item.getValue() instanceof String)) continue;
            try {
                JSONObject value = new JSONObject((String)item.getValue());
                String relay = Invitation.relay(value.getString("relay")), pin = Invitation.pin(value.getString("pin"));
                if (item.getKey().equals(LABEL + entry(relay, pin)) && saved(relay, pin)) {
                    hosts.add(new NamedHost(relay, pin, value.getString("name")));
                }
            } catch (Exception ignored) { /* Ignore malformed display metadata. */ }
        }
        hosts.sort((a, b) -> a.name.compareToIgnoreCase(b.name));
        return hosts;
    }

    private static KeyStore store() throws Exception {
        KeyStore store = KeyStore.getInstance("AndroidKeyStore");
        store.load(null);
        return store;
    }
    private SecretKey key(boolean create) throws Exception {
        KeyStore store = store();
        if (store.containsAlias(ALIAS)) return (SecretKey) store.getKey(ALIAS, null);
        if (!create) throw new IOException("设备凭据不可用。");
        KeyGenerator generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
        generator.init(new KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
            .setKeySize(256).setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build());
        return generator.generateKey();
    }
    private static byte[] context(String relay, String pin) {
        return ("Cage saved host v1\n" + relay + "\n" + pin).getBytes(StandardCharsets.UTF_8);
    }
    synchronized void save(String relay, String pin, String lookup) throws Exception {
        SharedPreferences.Editor change = prefs.edit().putString("relay", relay).putString("pin", pin);
        String previousRelay = prefs.getString("relay", ""), previousPin = prefs.getString("pin", "");
        if (prefs.contains(SEALED)) {
            String old = entry(previousRelay, previousPin);
            change.putString(old, prefs.getString(SEALED, ""));
            // An older version may know only the last host's public address.
            if (!matches(relay, pin) && !prefs.contains(LABEL + old)) rememberName(previousRelay, previousPin, "");
        }
        if (lookup != null) {
            Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
            cipher.init(Cipher.ENCRYPT_MODE, key(true));
            cipher.updateAAD(context(relay, pin));
            byte[] plain = lookup.getBytes(StandardCharsets.UTF_8);
            byte[] encrypted;
            try { encrypted = cipher.doFinal(plain); } finally { Arrays.fill(plain, (byte) 0); }
            String value = Base64.encodeToString(cipher.getIV(), Base64.NO_WRAP) + "." + Base64.encodeToString(encrypted, Base64.NO_WRAP);
            change.putString(SEALED, value).putString(entry(relay, pin), value);
        } else if (!matches(relay, pin)) {
            String saved = prefs.getString(entry(relay, pin), null);
            if (saved == null) change.remove(SEALED); else change.putString(SEALED, saved);
        }
        if (!change.commit()) throw new IOException("无法保存主机。");
    }
    synchronized String lookup(String relay, String pin) throws Exception {
        String value = matches(relay,pin) ? prefs.getString(SEALED, "") : prefs.getString(entry(relay, pin), "");
        String[] parts = value.split("\\.", -1);
        if (parts.length != 2) throw new IOException("无可用重连凭据。");
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.DECRYPT_MODE, key(false), new GCMParameterSpec(128, Base64.decode(parts[0], Base64.NO_WRAP)));
        cipher.updateAAD(context(relay, pin));
        byte[] plain = cipher.doFinal(Base64.decode(parts[1], Base64.NO_WRAP));
        try {
            String token = StandardCharsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(plain)).toString();
            if (!Invitation.capability(token)) throw new IOException("重连凭据无效。");
            return token;
        } finally { Arrays.fill(plain, (byte) 0); }
    }
    synchronized void forget(String relay, String pin) throws Exception {
        // Other computers share the encryption key. Forget only the selected host.
        String key = entry(relay, pin);
        SharedPreferences.Editor change = prefs.edit().remove(key).remove(LABEL + key);
        if (matches(relay, pin)) change.remove(SEALED).remove("relay").remove("pin");
        if (!change.commit()) throw new IOException("无法移除主机。");
    }
}
