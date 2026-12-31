package com.github.kolyasotnichenko.holdfast;

import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.security.GeneralSecurityException;
import java.security.KeyStore;
import java.security.SecureRandom;
import java.util.Arrays;
import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;
import org.json.JSONException;
import org.json.JSONObject;

/**
 * Ключі користувача й вузла (GUI-2). У файлі лежить лише шифр, а ключ до нього створює й нікому
 * не віддає Android Keystore.
 */
final class Keys {
  private static final String STORE = "AndroidKeyStore";
  private static final String ALIAS = "holdfast-keys";
  private static final String CIPHER = "AES/GCM/NoPadding";
  private static final int NONCE = 12;
  private static final byte[] CONTEXT = "holdfast/app-keys/v1".getBytes(StandardCharsets.UTF_8);

  private final File file;

  Keys(File dir) { file = new File(dir, "keys"); }

  /** Повертає ключі, а першого разу створює їх. Якщо файл є, але не читається, кидає помилку. */
  synchronized JSONObject load() throws GeneralSecurityException, IOException, JSONException {
    if (file.exists()) {
      JSONObject keys = new JSONObject(new String(open(Files.readAllBytes(file.toPath())), StandardCharsets.UTF_8));
      if (!isSeed(keys.getString("user")) || !isSeed(keys.getString("node"))) throw new IOException("the key file is damaged");
      return keys;
    }
    JSONObject keys = new JSONObject().put("user", seed()).put("node", seed());
    save(seal(keys.toString().getBytes(StandardCharsets.UTF_8)));
    return keys;
  }

  private static byte[] seal(byte[] plain) throws GeneralSecurityException, IOException {
    KeyGenerator generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, STORE);
    generator.init(new KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
        .setKeySize(256).setBlockModes(KeyProperties.BLOCK_MODE_GCM).setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build());
    Cipher cipher = Cipher.getInstance(CIPHER);
    cipher.init(Cipher.ENCRYPT_MODE, generator.generateKey());
    cipher.updateAAD(CONTEXT);
    ByteArrayOutputStream out = new ByteArrayOutputStream();
    if (cipher.getIV().length != NONCE) throw new GeneralSecurityException("unexpected nonce length");
    out.write(cipher.getIV());
    out.write(cipher.doFinal(plain));
    return out.toByteArray();
  }

  private static byte[] open(byte[] sealed) throws GeneralSecurityException, IOException {
    KeyStore store = KeyStore.getInstance(STORE);
    store.load(null);
    SecretKey key = (SecretKey) store.getKey(ALIAS, null);
    if (key == null || sealed.length < NONCE) throw new IOException("the key file cannot be opened");
    Cipher cipher = Cipher.getInstance(CIPHER);
    cipher.init(Cipher.DECRYPT_MODE, key, new GCMParameterSpec(128, sealed, 0, NONCE));
    cipher.updateAAD(CONTEXT);
    return cipher.doFinal(Arrays.copyOfRange(sealed, NONCE, sealed.length));
  }

  /** Або весь файл на диску, або нічого. */
  private void save(byte[] data) throws IOException {
    File temp = new File(file.getPath() + ".tmp");
    try (FileOutputStream out = new FileOutputStream(temp)) {
      out.write(data);
      out.getFD().sync();
    }
    if (!temp.renameTo(file)) throw new IOException("cannot save the keys");
  }

  private static String seed() {
    byte[] raw = new byte[32];
    new SecureRandom().nextBytes(raw);
    StringBuilder hex = new StringBuilder();
    for (byte b : raw) hex.append(String.format("%02x", b));
    return hex.toString();
  }

  private static boolean isSeed(String s) { return s.matches("[0-9a-f]{64}"); }
}
