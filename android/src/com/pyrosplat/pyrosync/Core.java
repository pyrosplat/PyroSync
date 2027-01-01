package com.pyrosplat.pyrosync;

import android.content.Context;
import java.io.File;
import java.io.IOException;

/** Starts the PyroSync engine, the same program the PCs run, packed in the app as libpyrosync.so. */
final class Core {
    static Process start(Context c, String key, boolean check) throws IOException {
        File exe = new File(c.getApplicationInfo().nativeLibraryDir, "libpyrosync.so");
        File dir = new File(c.getFilesDir(), "pyrosync");
        dir.mkdirs();
        ProcessBuilder b = check
            ? new ProcessBuilder(exe.getPath(), "-viewer", dir.getPath(), "-check")
            : new ProcessBuilder(exe.getPath(), "-viewer", dir.getPath());
        b.environment().put("PYROSYNC_KEY", key);
        b.environment().put("HOME", c.getFilesDir().getPath());
        b.environment().put("TMPDIR", c.getCacheDir().getPath());
        b.redirectError(new File(c.getCacheDir(), check ? "check.log" : "core.log"));
        return b.start();
    }

    private Core() {}
}
