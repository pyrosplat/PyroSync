"""Turns the Ludusavi manifest into app/data/games.json.gz for the game finder: python3 tools/games.py manifest.yaml
Manifest: https://github.com/mtkennerly/ludusavi-manifest (MIT), compiled from PCGamingWiki."""
import gzip, json, re, sys, yaml
ROOTS = {"home", "winAppData", "winLocalAppData", "winLocalAppDataLow", "winDocuments", "winPublic", "winProgramData", "xdgData", "xdgConfig", "base"}
out, roots = [], {}
def os_of(when):
    if not when: return "a"
    s = {w.get("os") for w in when}
    if None in s: return "a"
    w, l = "windows" in s, "linux" in s
    return "a" if w and l else "w" if w else "l" if l else ""
for name, g in yaml.load(open(sys.argv[1], encoding="utf-8"), yaml.CSafeLoader).items():
    if g.get("alias"): continue
    ids = [i for i in [g.get("steam", {}).get("id"), *g.get("id", {}).get("steamExtra", [])] if i]
    save, conf = [], []
    for p, f in (g.get("files") or {}).items():
        m = re.match(r"<(\w+)>/(.+)", p); tags = (f or {}).get("tags") or []; o = os_of((f or {}).get("when"))
        if m: roots[m[1]] = roots.get(m[1], 0) + 1
        if not m or m[1] not in ROOTS or not o: continue
        p = re.sub(r"/\*\*$", "", p.rstrip("/"))
        if "save" in tags: save.append(o + p)
        elif "config" in tags: conf.append(o + p)
    if not save: continue
    exes = []
    for p in g.get("launch") or {}:
        x = p.rsplit("/", 1)[-1]
        if x.lower().endswith(".exe") and not re.search(r"setup|config|crash|unins|redist|settings|launch|protected|start_", x, re.I) and x not in exes: exes.append(x)
    out.append({"n": name, "i": ids, "c": bool(g.get("cloud", {}).get("steam")), "d": list(g.get("installDir") or {}), "x": exes[:4], "s": save, "o": conf})
raw = json.dumps(out, ensure_ascii=False, separators=(",", ":")).encode()
with open("app/data/games.json.gz", "wb") as f:
    with gzip.GzipFile("", "wb", 9, f, 0) as z: z.write(raw)
print(len(out), "games", len(raw), "bytes", sorted(roots.items(), key=lambda x: -x[1])[:16])
