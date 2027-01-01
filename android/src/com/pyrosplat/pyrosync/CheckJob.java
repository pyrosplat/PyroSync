package com.pyrosplat.pyrosync;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import org.json.JSONArray;
import org.json.JSONObject;

/** Looks at the share about every 15 minutes and notifies about anything new. */
public class CheckJob extends JobService {
    private volatile Process running;

    static SharedPreferences prefs(Context c) { return c.getSharedPreferences("alerts", MODE_PRIVATE); }

    static boolean wants(Context c, String kind) {
        return prefs(c).getBoolean("save".equals(kind) ? "save" : "conflict", !"save".equals(kind));
    }

    static String wanted(Context c) { return "{\"conflict\":" + wants(c, "conflict") + ",\"save\":" + wants(c, "save") + "}"; }

    static void want(Context c, String kind, boolean on) {
        prefs(c).edit().putBoolean("save".equals(kind) ? "save" : "conflict", on).apply();
    }

    static void schedule(Context c) {
        JobScheduler js = c.getSystemService(JobScheduler.class);
        if (js.getPendingJob(1) != null) return;
        js.schedule(new JobInfo.Builder(1, new ComponentName(c, CheckJob.class))
            .setPeriodic(15 * 60 * 1000L).setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY).setPersisted(true).build());
    }

    @Override public boolean onStartJob(final JobParameters p) {
        new Thread() {
            @Override public void run() {
                try { check(); } catch (Exception e) { /* server out of reach: try again next time */ }
                jobFinished(p, false);
            }
        }.start();
        return true;
    }

    @Override public boolean onStopJob(JobParameters p) {
        Process r = running;
        if (r != null) r.destroy();
        return false;
    }

    private void check() throws Exception {
        final Process r = Core.start(this, "", true);
        running = r;
        Thread limit = new Thread() {
            @Override public void run() {
                try { if (!r.waitFor(90, TimeUnit.SECONDS)) r.destroy(); } catch (InterruptedException e) { r.destroy(); }
            }
        };
        limit.start();
        StringBuilder s = new StringBuilder();
        BufferedReader in = new BufferedReader(new InputStreamReader(r.getInputStream(), "UTF-8"));
        for (String l; (l = in.readLine()) != null; ) s.append(l);
        if (r.waitFor() != 0) return;

        JSONObject all = new JSONObject(s.toString());
        SavesWidget.set(this, all.getJSONArray("widget").toString());
        JSONArray a = all.getJSONArray("alerts");
        SharedPreferences prefs = prefs(this);
        Set<String> before = prefs.getStringSet("seen", null), now = new HashSet<String>();
        NotificationManager nm = getSystemService(NotificationManager.class);
        nm.createNotificationChannel(new NotificationChannel("conflict", "Conflicts and problems", NotificationManager.IMPORTANCE_HIGH));
        nm.createNotificationChannel(new NotificationChannel("save", "New saves", NotificationManager.IMPORTANCE_LOW));
        for (int i = 0; i < a.length(); i++) {
            JSONObject x = a.getJSONObject(i);
            String key = x.getString("key"), kind = x.getString("kind");
            now.add(key);
            boolean save = "save".equals(kind);
            if (before != null ? before.contains(key) : save) continue; // seen already, or simply the first look
            if (!wants(this, kind)) continue;
            Intent open = new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            nm.notify(key.hashCode(), new Notification.Builder(this, save ? "save" : "conflict")
                .setSmallIcon(R.drawable.status).setColor(getColor(R.color.hot))
                .setContentTitle(x.getString("title")).setContentText(x.getString("text"))
                .setStyle(new Notification.BigTextStyle().bigText(x.getString("text")))
                .setContentIntent(PendingIntent.getActivity(this, 0, open, PendingIntent.FLAG_IMMUTABLE))
                .setAutoCancel(true).build());
        }
        if (before != null) for (String k : before) if (!now.contains(k)) nm.cancel(k.hashCode()); // settled elsewhere
        prefs.edit().putStringSet("seen", now).apply();
    }
}
