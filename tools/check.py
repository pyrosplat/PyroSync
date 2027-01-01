"""Checks the script in each page. Run before building a release: python3 tools/check.py"""
import re, subprocess, sys, tempfile
play = open("app/web/play.html").read()
for name in ("ui.html", "phone.html"):
    page = open("app/web/" + name).read().replace("<!--play-->", play)
    with tempfile.NamedTemporaryFile("w", suffix=".js", delete=False) as f:
        f.write("\n".join(re.findall(r"<script>(.*?)</script>", page, re.S)))
    if subprocess.run(["node", "--check", f.name]).returncode:
        sys.exit(name + " has a mistake in its script")
print("pages ok")
