package com.pyrosplat.pyrosync;

import android.app.PendingIntent;
import android.appwidget.AppWidgetManager;
import android.appwidget.AppWidgetProvider;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.text.format.DateFormat;
import android.widget.RemoteViews;
import java.util.Date;
import org.json.JSONArray;

/** The latest save and who is playing, on the home screen. Filled by the app and by the background check. */
public class SavesWidget extends AppWidgetProvider {
    @Override public void onUpdate(Context c, AppWidgetManager m, int[] ids) {
        CheckJob.schedule(c);
        for (int id : ids) m.updateAppWidget(id, draw(c));
    }

    static void set(Context c, String json) {
        CheckJob.prefs(c).edit().putString("widget", json).putLong("widgetAt", System.currentTimeMillis()).apply();
        AppWidgetManager m = AppWidgetManager.getInstance(c);
        int[] ids = m.getAppWidgetIds(new ComponentName(c, SavesWidget.class));
        if (ids.length > 0) m.updateAppWidget(ids, draw(c));
    }

    private static RemoteViews draw(Context c) {
        RemoteViews v = new RemoteViews(c.getPackageName(), R.layout.widget);
        v.removeAllViews(R.id.root);
        long at = CheckJob.prefs(c).getLong("widgetAt", 0);
        String when = at == 0 ? "" : " (" + DateFormat.getTimeFormat(c).format(new Date(at)) + ")";
        int shown = 0;
        try {
            JSONArray a = new JSONArray(CheckJob.prefs(c).getString("widget", "[]"));
            for (; shown < a.length() && shown < 3; shown++) {
                JSONArray g = a.getJSONArray(shown);
                String status = g.getString(1);
                row(c, v, g.getString(0), status + when, g.getString(2), status.startsWith("Needs") ? 0xfff2c14e
                    : status.startsWith("Playing") ? 0xffff8a3d : status.startsWith("Up to") ? 0xff7fc98b : 0xffb0ada8);
            }
        } catch (Exception e) { /* shown as empty */ }
        if (shown == 0) row(c, v, "PyroSync", "Open the app to connect", "", 0xffb0ada8);
        Intent open = new Intent(c, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        v.setOnClickPendingIntent(R.id.root, PendingIntent.getActivity(c, 0, open, PendingIntent.FLAG_IMMUTABLE));
        return v;
    }

    private static void row(Context c, RemoteViews into, String name, String status, String detail, int color) {
        RemoteViews r = new RemoteViews(c.getPackageName(), R.layout.widget_row);
        r.setTextViewText(R.id.name, name);
        r.setTextViewText(R.id.status, status);
        r.setTextColor(R.id.status, color);
        r.setTextViewText(R.id.detail, detail);
        into.addView(R.id.root, r);
    }
}
