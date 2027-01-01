package com.pyrosplat.pyrosync;

import android.Manifest;
import android.app.Activity;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.content.pm.PackageInstaller;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.drawable.ColorDrawable;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.webkit.JavascriptInterface;
import android.view.View;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Toast;
import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.security.SecureRandom;
import java.util.Collections;

public class MainActivity extends Activity {
    private static final String INSTALL = "com.pyrosplat.pyrosync.INSTALL";
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final Runnable sleep = new Runnable() { @Override public void run() { stopCore(); } };
    private String key;
    private WebView web;
    private ValueCallback<Uri[]> picking;
    private Process core;
    private String origin = "";
    private long lastStart;

    @Override protected void onCreate(Bundle b) {
        super.onCreate(b);
        byte[] r = new byte[24];
        new SecureRandom().nextBytes(r);
        StringBuilder s = new StringBuilder();
        for (byte x : r) s.append(String.format("%02x", x));
        key = s.toString();

        web = new WebView(this);
        web.setBackgroundColor(getColor(R.color.bg));
        web.getSettings().setJavaScriptEnabled(true);
        web.getSettings().setAllowFileAccess(false);
        web.getSettings().setAllowContentAccess(false);
        web.addJavascriptInterface(new Bridge(), "App");
        web.setWebViewClient(new WebViewClient() {
            @Override public boolean shouldOverrideUrlLoading(WebView v, WebResourceRequest q) {
                return !(origin.length() > 0 && q.getUrl().toString().startsWith(origin)); // never leave our own page
            }
        });
        web.setWebChromeClient(new WebChromeClient() {
            @Override public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> done, FileChooserParams q) {
                if (picking != null) picking.onReceiveValue(null);
                picking = done;
                boolean image = false;
                for (String t : q.getAcceptTypes()) image = image || t.startsWith("image/");
                // Zips are offered under many type names, so any file can be picked; the engine checks it.
                Intent i = new Intent(Intent.ACTION_GET_CONTENT).addCategory(Intent.CATEGORY_OPENABLE).setType(image ? "image/*" : "*/*");
                try {
                    startActivityForResult(i, 7);
                    return true;
                } catch (Exception e) {
                    picking = null;
                    done.onReceiveValue(null);
                    Toast.makeText(MainActivity.this, "This phone has no app to pick files with.", Toast.LENGTH_LONG).show();
                    return true;
                }
            }
        });
        setContentView(web);
        bars(getSharedPreferences("look", MODE_PRIVATE).getInt("bg", getColor(R.color.bg)),
            getSharedPreferences("look", MODE_PRIVATE).getInt("nav", getColor(R.color.nav)),
            getSharedPreferences("look", MODE_PRIVATE).getBoolean("light", false));
        CheckJob.schedule(this);
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED)
            requestPermissions(new String[] {Manifest.permission.POST_NOTIFICATIONS}, 1);
    }

    @Override protected void onStart() {
        super.onStart();
        ui.removeCallbacks(sleep);
        getSystemService(NotificationManager.class).cancelAll();
        if (core == null || !core.isAlive()) startCore();
        web.onResume();
    }

    /** Android answers an update request here, first to ask the person to confirm it. */
    @Override protected void onNewIntent(Intent i) {
        super.onNewIntent(i);
        if (!INSTALL.equals(i.getAction())) return;
        int status = i.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            Intent ask = i.getParcelableExtra(Intent.EXTRA_INTENT);
            if (ask != null) startActivity(ask);
        } else if (status != PackageInstaller.STATUS_SUCCESS && status != PackageInstaller.STATUS_FAILURE_ABORTED) {
            Toast.makeText(this, "Android couldn't install the update: " + i.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE), Toast.LENGTH_LONG).show();
        }
    }

    private void install(File apk) throws Exception {
        PackageInstaller in = getPackageManager().getPackageInstaller();
        PackageInstaller.SessionParams p = new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
        p.setAppPackageName(getPackageName());
        int id = in.createSession(p);
        PackageInstaller.Session s = in.openSession(id);
        try {
            InputStream from = new FileInputStream(apk);
            OutputStream to = s.openWrite("pyrosync", 0, apk.length());
            byte[] b = new byte[65536];
            for (int n; (n = from.read(b)) > 0; ) to.write(b, 0, n);
            s.fsync(to);
            to.close();
            from.close();
            Intent back = new Intent(this, MainActivity.class).setAction(INSTALL);
            int flags = PendingIntent.FLAG_UPDATE_CURRENT | (Build.VERSION.SDK_INT >= 31 ? PendingIntent.FLAG_MUTABLE : 0);
            s.commit(PendingIntent.getActivity(this, 2, back, flags).getIntentSender());
        } finally {
            s.close();
        }
    }

    @Override protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request != 7 || picking == null) return;
        Uri file = result == RESULT_OK && data != null ? data.getData() : null;
        picking.onReceiveValue(file == null ? null : new Uri[] {file});
        picking = null;
    }

    /** Colors the parts of the screen around the page to match the theme. */
    private void bars(int bg, int nav, boolean light) {
        getWindow().setStatusBarColor(bg);
        getWindow().setNavigationBarColor(nav);
        getWindow().setBackgroundDrawable(new ColorDrawable(bg));
        web.setBackgroundColor(bg);
        web.setSystemUiVisibility(light ? View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR : 0);
    }

    @Override protected void onStop() {
        super.onStop();
        web.onPause();
        if (picking == null) ui.postDelayed(sleep, 60000); // long enough to finish a change that was just made
    }

    @Override protected void onDestroy() {
        ui.removeCallbacks(sleep);
        stopCore();
        web.destroy();
        super.onDestroy();
    }

    @Override public void onBackPressed() {
        web.evaluateJavascript("!!(window.goBack && goBack())", new ValueCallback<String>() {
            @Override public void onReceiveValue(String v) { if (!"true".equals(v)) moveTaskToBack(true); }
        });
    }

    private void startCore() {
        stopCore();
        lastStart = System.currentTimeMillis();
        final Process p;
        try {
            p = Core.start(this, key, false);
        } catch (Exception e) {
            broken();
            return;
        }
        core = p;
        new Thread() {
            @Override public void run() {
                String line = null;
                try {
                    line = new BufferedReader(new InputStreamReader(p.getInputStream(), "UTF-8")).readLine();
                } catch (Exception e) { /* shown below */ }
                final String port = line != null && line.matches("PORT \\d+") ? line.substring(5) : null;
                ui.post(new Runnable() {
                    @Override public void run() {
                        if (core != p || isDestroyed()) return;
                        if (port == null) { broken(); return; }
                        origin = "http://127.0.0.1:" + port + "/";
                        web.loadUrl(origin);
                    }
                });
            }
        }.start();
    }

    private void stopCore() {
        if (core != null) core.destroy();
        core = null;
    }

    private void broken() {
        origin = "";
        web.loadData("<body style='background:%23181818;color:%23f1f0ee;font:17px sans-serif;padding:24px'>"
            + "PyroSync couldn't start on this phone. Close the app and open it again. It needs a 64-bit ARM phone.</body>", "text/html", "UTF-8");
    }

    private final class Bridge {
        @JavascriptInterface public String key() { return key; }
        @JavascriptInterface public String server() { return getString(R.string.server); }
        @JavascriptInterface public String getAlerts() { return CheckJob.wanted(MainActivity.this); }
        @JavascriptInterface public void setAlerts(String kind, boolean on) { CheckJob.want(MainActivity.this, kind, on); }

        @JavascriptInterface public String lookup(String host) {
            try {
                for (InetAddress a : InetAddress.getAllByName(host)) if (a instanceof Inet4Address) return a.getHostAddress();
            } catch (Exception e) { /* not found */ }
            return "";
        }

        /** This phone's own local networks, as "192.168.1,10.0.0". */
        @JavascriptInterface public String nets() {
            StringBuilder s = new StringBuilder();
            try {
                for (NetworkInterface n : Collections.list(NetworkInterface.getNetworkInterfaces()))
                    for (InetAddress a : Collections.list(n.getInetAddresses()))
                        if (a instanceof Inet4Address && a.isSiteLocalAddress()) {
                            String ip = a.getHostAddress();
                            s.append(s.length() > 0 ? "," : "").append(ip, 0, ip.lastIndexOf('.'));
                        }
            } catch (Exception e) { /* none */ }
            return s.toString();
        }

        @JavascriptInterface public void widget(String lines) { SavesWidget.set(MainActivity.this, lines); }

        /** Installs an update the engine already checked. Returns a message if the person has to do something first. */
        @JavascriptInterface public String install(String path) {
            try {
                File apk = new File(path).getCanonicalFile();
                if (!apk.equals(new File(getFilesDir(), "pyrosync/update.apk").getCanonicalFile())) return "That isn't an update.";
                if (!getPackageManager().canRequestPackageInstalls()) {
                    startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName())));
                    return "Allow PyroSync to install apps, then come back and tap Update again.";
                }
                MainActivity.this.install(apk);
                return "";
            } catch (Exception e) {
                return "Couldn't start the update: " + e.getMessage();
            }
        }

        @JavascriptInterface public boolean dark() {
            return (getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK) != Configuration.UI_MODE_NIGHT_NO;
        }

        @JavascriptInterface public void bars(String bg, String nav, final boolean light) {
            final int b, n;
            try {
                b = Color.parseColor(bg);
                n = Color.parseColor(nav);
            } catch (IllegalArgumentException e) {
                return;
            }
            getSharedPreferences("look", MODE_PRIVATE).edit().putInt("bg", b).putInt("nav", n).putBoolean("light", light).apply();
            ui.post(new Runnable() { @Override public void run() { if (!isDestroyed()) MainActivity.this.bars(b, n, light); } });
        }

        /** The network's name servers, for cover searches. */
        @JavascriptInterface public String dns() {
            StringBuilder s = new StringBuilder();
            ConnectivityManager c = getSystemService(ConnectivityManager.class);
            LinkProperties l = c.getLinkProperties(c.getActiveNetwork());
            if (l != null) for (InetAddress a : l.getDnsServers())
                if (!a.isLinkLocalAddress()) s.append(s.length() > 0 ? "," : "").append(a.getHostAddress());
            return s.toString();
        }

        @JavascriptInterface public void restart() {
            ui.post(new Runnable() {
                @Override public void run() { if (System.currentTimeMillis() - lastStart > 8000) startCore(); }
            });
        }
    }
}
