"""Makes the downloads of a release for Linux and macOS, with the names of v0.5, in dist/.

Usage: python packaging/package.py linux|appimage|macos [--test]

The interface must be in build/ (bun run build). Any system makes them all, except the
AppImage, which takes GTK and WebKit from the Linux it is made on, and the .dmg, which
Windows cannot make.

The programs take the place of v0.5 and use its settings. With --test they are a
LowNotes apart: a portable archive for Linux, another application for macOS.
"""

import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import tarfile
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
STAGE = ROOT / "bin" / "packages"
DIST = ROOT / "dist"
VERSION = json.loads((ROOT / "package.json").read_text(encoding="utf-8"))["version"]

SUMMARY = "Local-first Markdown notes with P2P sync"
DESCRIPTION = (
    "LowNotes keeps Markdown notes in a folder you choose, syncs paired devices directly over "
    "encrypted P2P connections, supports real-time collaborative editing and offers an optional "
    "assistant with local or remote AI providers."
)
# Go 1.27 does not run on an older macOS.
MACOS_MINIMUM = "13.0"

# What starts an AppImage, in the version that Wails 3.1.0 wants.
RUNTIME = "https://github.com/AppImage/type2-runtime/releases/download/continuous/runtime-x86_64"
RUNTIME_SHA256 = "617aa77314d57c8b8e4fae9c3f0b35af7b30d5529cb69e98f64f92510ed98a46"


def run(*command, cwd=ROOT, **environment):
    print("+", *command, flush=True)
    subprocess.run([str(part) for part in command], cwd=cwd, check=True, env={**os.environ, **environment})


def clean(folder):
    shutil.rmtree(folder, ignore_errors=True)
    folder.mkdir(parents=True)
    return folder


def text(path):
    """A text file as Linux and macOS have it, whatever git did to its lines."""
    return path.read_bytes().replace(b"\r\n", b"\n")


def compile_go(system, arch, package, output, published=True, linux_format=""):
    flags = ["-w", "-s"]
    if published:
        flags += ["-X", "lownotes/internal/local.Published=yes"]
    if linux_format:
        flags += ["-X", f"lownotes/internal/updates.Package={linux_format}"]
    # GTK 3 and WebKitGTK 4.1 are what v0.5 needs. Its updater installs this package
    # with dpkg or rpm, which cannot bring a new dependency.
    tags = "production purego" + (" gtk3" if system == "linux" else "")
    run("go", "build", "-tags", tags, "-trimpath", "-buildvcs=false", "-ldflags", " ".join(flags), "-o", output, package,
        GOOS=system, GOARCH=arch, CGO_ENABLED="0")


def publish(source, name):
    """Moves a file to dist/, beside its checksum."""
    DIST.mkdir(exist_ok=True)
    target = DIST / name
    os.replace(source, target)
    digest = hashlib.sha256(target.read_bytes()).hexdigest()
    (DIST / f"{name}.sha256").write_text(f"{digest}  {name}\n", encoding="utf-8", newline="\n")
    print(f"{target.relative_to(ROOT)}  {target.stat().st_size:,} bytes", flush=True)


def archive(output, entries):
    """Writes a .tar.gz of (name, bytes, executable). Windows has no such modes on disk."""
    with open(output, "wb") as file, gzip.GzipFile("", "wb", mtime=0, fileobj=file) as packed:
        with tarfile.open(fileobj=packed, mode="w", format=tarfile.PAX_FORMAT) as tar:
            folders = {str(parent) for name, _, _ in entries for parent in Path(name).parents if str(parent) != "."}
            for folder in sorted(name.replace("\\", "/") for name in folders):
                info = tarfile.TarInfo(folder)
                info.type, info.mode = tarfile.DIRTYPE, 0o755
                tar.addfile(info)
            for name, data, executable in entries:
                info = tarfile.TarInfo(name)
                info.size, info.mode = len(data), 0o755 if executable else 0o644
                tar.addfile(info, io.BytesIO(data))


def nfpm_config(kind, program, bridge, desktop):
    """What is in a .deb, .rpm or Arch package. The names are those of v0.5, which it replaces."""
    file = lambda source, target, mode: {"src": Path(source).as_posix(), "dst": target, "file_info": {"mode": mode}}
    icons = ROOT / "packaging/linux/icons"
    arch = kind == "archlinux"
    config = {
        "name": "lownotes-bin" if arch else "low-notes",
        "arch": "amd64",
        "platform": "linux",
        "version": VERSION,
        "release": "1",
        "section": "utils",
        "priority": "optional",
        "maintainer": "LowBloat <contato@fabioharaujo.com.br>",
        "vendor": "LowBloat",
        "homepage": "https://github.com/LowBloat/LowNotes",
        "license": "AGPL-3.0-only",
        "description": SUMMARY if arch else f"{SUMMARY}\n{DESCRIPTION}",
        "depends": {
            "deb": ["libwebkit2gtk-4.1-0", "libgtk-3-0"],
            "rpm": ["libwebkit2gtk-4.1.so.0()(64bit)", "libgtk-3.so.0()(64bit)"],
            "archlinux": ["webkit2gtk-4.1", "gtk3", "dbus"],
        }[kind],
        "contents": [
            file(program, "/usr/bin/lownotes", 0o755),
            file(bridge, "/usr/bin/lownotes-mcp", 0o755),
            file(desktop, f"/usr/share/applications/{'lownotes' if arch else 'LowNotes'}.desktop", 0o644),
        ] + [
            file(icons / f"{size}.png", f"/usr/share/icons/hicolor/{folder}/apps/lownotes.png", 0o644)
            for size, folder in ((32, "32x32"), (64, "64x64"), (128, "128x128"), (256, "256x256@2"))
        ],
    }
    if arch:
        config |= {"provides": ["lownotes"], "conflicts": ["lownotes"], "archlinux": {"packager": config["maintainer"]}}
    if kind == "rpm":
        config["rpm"] = {"summary": SUMMARY}
    return config


def linux(test):
    stage = clean(STAGE / "linux")
    bridge, desktop = stage / "lownotes-mcp", stage / "LowNotes.desktop"
    desktop.write_bytes(text(ROOT / "packaging/linux/LowNotes.desktop"))
    compile_go("linux", "amd64", "./cmd/lownotes-mcp", bridge, not test)
    plain = stage / "lownotes"
    compile_go("linux", "amd64", ".", plain, not test)

    portable = stage / "portable.tar.gz"
    archive(portable, [
        ("LowNotes", plain.read_bytes(), True),
        ("lownotes-mcp", bridge.read_bytes(), True),
        ("README.md", text(ROOT / "README.md"), False),
        ("LICENSE", text(ROOT / "LICENSE"), False),
    ])
    publish(portable, f"LowNotes-{VERSION}-linux-x64-portable{'-test' if test else ''}.tar.gz")
    if test:
        return

    # A .deb or .rpm only updates itself when its program was built as one. pacman
    # updates the Arch package, so that one has the program of the portable archive.
    for kind, name in (("deb", "linux-x64.deb"), ("rpm", "linux-x64.rpm"), ("archlinux", "linux-x86_64.pkg.tar.zst")):
        program = plain
        if kind != "archlinux":
            program = stage / f"lownotes-{kind}"
            compile_go("linux", "amd64", ".", program, linux_format=kind)
        config = stage / f"{kind}.yaml"
        config.write_text(json.dumps(nfpm_config(kind, program, bridge, desktop), indent=2), encoding="utf-8")
        run("wails3", "tool", "package", "-name", "package", "-format", kind, "-config", config, "-out", stage)
        publish(stage / f"package.{name.split('.', 1)[1]}", f"LowNotes-{VERSION}-{name}")


def appimage_runtime(folder):
    """Puts the runtime where Wails looks for it. Wails would get it from the API of GitHub, which
    refuses an address that asks too often. It still does when this fails."""
    try:
        with urllib.request.urlopen(RUNTIME, timeout=60) as response:
            data = response.read()
    except OSError as error:
        print("AppImage runtime: left to Wails:", error, flush=True)
        return
    if hashlib.sha256(data).hexdigest() != RUNTIME_SHA256:
        print("AppImage runtime: left to Wails: another version was published", flush=True)
        return
    folder.mkdir(parents=True)
    (folder / f"runtime-{RUNTIME_SHA256}").write_bytes(data)


def appimage(test):
    """Wails adds the GTK and WebKit of this Linux, and the runtime of AppImage, which it downloads and checks."""
    stage = clean(STAGE / "appimage")
    compile_go("linux", "amd64", ".", stage / "bin/lownotes", not test, linux_format="appimage")
    compile_go("linux", "amd64", "./cmd/lownotes-mcp", stage / "bin/lownotes-mcp", not test)
    (stage / "LowNotes.desktop").write_bytes(text(ROOT / "packaging/linux/LowNotes.desktop"))
    shutil.copy(ROOT / "packaging/linux/icons/256.png", stage / "lownotes.png")
    # Wails looks into /lib first, where Ubuntu has only a link to /usr/lib, and then breaks
    # the path of the helpers in its copy of WebKit: "/usr././webkit2gtk-4.1". So it gets a
    # copy of the system without that link.
    for folder in ["usr/lib/x86_64-linux-gnu", "usr/share/glib-2.0/schemas", "etc/alternatives"]:
        shutil.copytree(Path("/") / folder, stage / "system" / folder, symlinks=True, ignore=shutil.ignore_patterns("*.a"))
    (stage / "wails.yaml").write_text(json.dumps(appimage_config(), indent=2), encoding="utf-8")
    appimage_runtime(stage / ".wails/tools/appimage/amd64")
    # "generate appimage" does not know a program that loads GTK by itself, as ours does.
    # The one that does is still an experiment in Wails 3.1.
    run("wails3", "build", "-skip-build", "-targets", "linux/amd64", "-formats", "appimage",
        cwd=stage, WAILS_EXP_USE_WAKE="1")
    publish(stage / "bin/lownotes-amd64.AppImage", f"LowNotes-{VERSION}-linux-x64{'-test' if test else ''}.AppImage")


def appimage_config():
    return {
        "version": 3,
        "project": {
            "name": "lownotes", "product_name": "LowNotes", "identifier": "dev.lowbloat.lownotes",
            "version": VERSION, "company": "LowBloat", "description": SUMMARY,
            "binary_name": "lownotes", "icon": "lownotes.png",
        },
        "build": {"output": "bin"},
        "binaries": {"lownotes-mcp": {"package": "."}},  # already built
        "packages": {"appimage": {"gtk_version": 3, "runtime_root": "system", "desktop_entry": "LowNotes.desktop"}},
    }


def info_plist(test):
    name = "LowNotes v6 test" if test else "LowNotes"
    return plistlib.dumps({
        "CFBundleDevelopmentRegion": "English",
        "CFBundleDisplayName": name,
        "CFBundleExecutable": "lownotes",
        "CFBundleIconFile": "icon.icns",
        "CFBundleIdentifier": "dev.lowbloat.lownotes" + (".v6test" if test else ""),
        "CFBundleInfoDictionaryVersion": "6.0",
        "CFBundleName": name,
        "CFBundlePackageType": "APPL",
        "CFBundleShortVersionString": VERSION,
        "CFBundleVersion": VERSION,
        "LSApplicationCategoryType": "public.app-category.productivity",
        "LSMinimumSystemVersion": MACOS_MINIMUM,
        "NSHighResolutionCapable": True,
        "NSHumanReadableCopyright": "Copyright © 2026 LowBloat. Licensed under AGPL-3.0-only.",
    })


def macos(test):
    stage = clean(STAGE / "macos")
    app = stage / ("LowNotes v6 test.app" if test else "LowNotes.app")
    programs, resources = app / "Contents/MacOS", app / "Contents/Resources"
    programs.mkdir(parents=True)
    resources.mkdir()
    # The AI apps start the bridge from beside the program, as in v0.5.
    for name, package in (("lownotes", "."), ("lownotes-mcp", "./cmd/lownotes-mcp")):
        parts = [stage / f"{name}-{arch}" for arch in ("arm64", "amd64")]
        for arch, part in zip(("arm64", "amd64"), parts):
            compile_go("darwin", arch, package, part, not test)
        run("wails3", "tool", "lipo", "-input", parts[0], "-input", parts[1], "-output", programs / name)
        (programs / name).chmod(0o755)
    (app / "Contents/Info.plist").write_bytes(info_plist(test))
    shutil.copy(ROOT / "packaging/macos/icon.icns", resources / "icon.icns")
    # Without a certificate. macOS still warns at the first start, but a bundle with no
    # seal is called damaged, and then has no "Open Anyway".
    run("wails3", "tool", "sign", "-identity", "-", "-input", app)

    ending = f"macos-universal{'-test' if test else ''}"
    packed = stage / "app.tar.gz"
    files = sorted(path for path in app.rglob("*") if path.is_file())
    archive(packed, [(path.relative_to(stage).as_posix(), path.read_bytes(), path.parent == programs) for path in files])
    publish(packed, f"LowNotes-{VERSION}-{ending}.app.tar.gz")
    if os.name == "nt":
        print("No .dmg: made on Windows, its programs have no permission to run.")
        return
    run("wails3", "tool", "package", "-format", "dmg", "-name", app.stem, "-out", stage,
        "-volume-icon", ROOT / "packaging/macos/icon.icns")
    publish(stage / f"{app.stem}.dmg", f"LowNotes-{VERSION}-{ending}.dmg")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("system", choices=["linux", "appimage", "macos"])
    parser.add_argument("--test", action="store_true", help="a LowNotes apart, with its own settings")
    options = parser.parse_args()
    {"linux": linux, "appimage": appimage, "macos": macos}[options.system](options.test)
