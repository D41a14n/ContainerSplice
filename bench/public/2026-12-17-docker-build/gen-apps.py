#!/usr/bin/env python3
"""Generate the two bench v3 build contexts (deterministic, standard library only).

    python3 bench/v3/gen-apps.py OUTDIR

OUTDIR/java/   build/financialweb04/apps/web/financialweb04.jar  (a Spring Boot style fat jar: 140 nested library jars
               and 600 class files, about 49 MB, mostly already compressed, like a real one)
OUTDIR/dotnet/ publish/  (an ASP.NET Core publish folder: 160 assemblies, config files and 300 static web files, about
               24 MB, partly compressible)
The Dockerfiles are written by run-v3.sh (they need the mirrored base reference). Same seed, same bytes: the script
prints a SHA-256 over every generated file so two runs can be compared.
"""
import hashlib
import io
import os
import random
import sys
import zipfile
from pathlib import Path

FIXED = (2026, 12, 1, 0, 0, 0)  # zip entry time, so the jar bytes do not depend on the clock


def blob(rng, size, text_share):
    """Bytes that compress roughly like code: a share of repeated tokens, the rest random."""
    words = [b"java/lang/Object", b"org/springframework/", b"Lcom/example/", b"<init>", b"()V", b"Code", b"LineNumberTable",
             b"System.Private.", b"Microsoft.AspNetCore.", b"get_", b"set_", b"public", b"static"]
    out = bytearray()
    while len(out) < size:
        if rng.random() < text_share:
            out += rng.choice(words)
        else:
            out += rng.randbytes(16)
    return bytes(out[:size])


def write_zip(entries, deflate):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        for name, data in entries:
            info = zipfile.ZipInfo(name, FIXED)
            info.compress_type = zipfile.ZIP_DEFLATED if deflate else zipfile.ZIP_STORED
            z.writestr(info, data)
    return buf.getvalue()


def java(root, rng):
    libs = []
    for i in range(140):
        classes = [("lib%03d/C%04d.class" % (i, j), blob(rng, rng.randint(800, 9000), 0.55)) for j in range(rng.randint(60, 140))]
        libs.append(("BOOT-INF/lib/library-%03d-1.%d.%d.jar" % (i, rng.randint(0, 9), rng.randint(0, 20)), write_zip(classes, True)))
    classes = [("BOOT-INF/classes/com/example/financialweb04/C%04d.class" % j, blob(rng, rng.randint(500, 6000), 0.55)) for j in range(600)]
    loader = [("org/springframework/boot/loader/L%03d.class" % j, blob(rng, rng.randint(500, 4000), 0.55)) for j in range(120)]
    meta = [("META-INF/MANIFEST.MF", b"Manifest-Version: 1.0\nMain-Class: org.springframework.boot.loader.launch.JarLauncher\n"
             b"Start-Class: com.example.financialweb04.Application\n")]
    jar = write_zip(meta + loader + classes, True)  # outer jar: classes deflated ...
    # ... nested jars stored, as Spring Boot does
    buf = io.BytesIO(jar)
    with zipfile.ZipFile(buf, "a") as z:
        for name, data in libs:
            info = zipfile.ZipInfo(name, FIXED)
            info.compress_type = zipfile.ZIP_STORED
            z.writestr(info, data)
    p = root / "java/build/financialweb04/apps/web/financialweb04.jar"
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_bytes(buf.getvalue())


def dotnet(root, rng):
    pub = root / "dotnet/publish"
    (pub / "wwwroot/css").mkdir(parents=True, exist_ok=True)
    (pub / "wwwroot/js").mkdir(parents=True, exist_ok=True)
    for i in range(160):
        size = int(rng.paretovariate(1.3) * 20_000)
        (pub / ("Financialweb04.Dependency%03d.dll" % i)).write_bytes(blob(rng, min(size, 2_500_000), 0.45))
    (pub / "Financialweb04.dll").write_bytes(blob(rng, 1_800_000, 0.45))
    (pub / "Financialweb04.deps.json").write_bytes(blob(rng, 120_000, 0.9))
    (pub / "Financialweb04.runtimeconfig.json").write_text('{"runtimeOptions":{"tfm":"net10.0"}}\n')
    (pub / "appsettings.json").write_text('{"Logging":{"LogLevel":{"Default":"Information"}},"AllowedHosts":"*"}\n')
    for i in range(300):
        sub, ext = ("css", "css") if i % 3 == 0 else ("js", "js")
        (pub / "wwwroot" / sub / ("site%03d.%s" % (i, ext))).write_bytes(blob(rng, rng.randint(2_000, 60_000), 0.95))


def main():
    root = Path(sys.argv[1])
    java(root, random.Random(1))
    dotnet(root, random.Random(2))
    h = hashlib.sha256()
    for p in sorted(x for x in root.rglob("*") if x.is_file()):
        h.update(p.relative_to(root).as_posix().encode() + b"\0" + hashlib.sha256(p.read_bytes()).digest())
    sizes = {app: sum(p.stat().st_size for p in (root / app).rglob("*") if p.is_file()) for app in ("java", "dotnet")}
    files = {app: sum(1 for p in (root / app).rglob("*") if p.is_file()) for app in ("java", "dotnet")}
    print("trees sha256 %s; java %d file(s) %.1f MB; dotnet %d files %.1f MB" % (
        h.hexdigest(), files["java"], sizes["java"] / 1e6, files["dotnet"], sizes["dotnet"] / 1e6))


if __name__ == "__main__":
    main()
