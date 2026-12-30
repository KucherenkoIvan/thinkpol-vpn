#!/usr/bin/env python3
"""What the `make release` of thinkpol's repositories have in common.

    files.py version [--try VERSION] CHECKOUT...
        the version tag that all the checkouts are at; fails if there is none, or if one
        has a change that isn't committed. VERSION is for trying: it needs no tag.
    files.py number [--version VERSION] CHECKOUT...
        for a system that compares versions: VERSION's number, or without one a number above the
        last release's that grows with every commit of any checkout; and how many commits there are
    files.py licences [--text FILE] [--other NAME FILE] [--go FOLDER PACKAGE OS/ARCH] [--built PROGRAM]
                      [--npm FOLDER] [--bundle SOURCEMAP] [--maven LIST] [--cargo FOLDER TARGET]...
        the texts of all that is in a program. --text is thinkpol's own, PROGRAM
        one that Go built, SOURCEMAP a page's, LIST has lines of a library's name, licence and authors, with tabs between
    files.py pack ARCHIVE FILE...
        a .tar.gz or .zip with the files in a folder of its name
    files.py check FOLDER VERSION CHECKOUT...
        unpacks what is in the folder, looks for what shouldn't go out, writes SHA256SUMS
"""

import argparse, getpass, hashlib, io, json, lzma, os, re, shutil, subprocess, sys, tarfile, tempfile, zipfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
PROGRAMS = re.compile(r"(thinkpol(-tray|-linux-\w+)?|tpol-admin)(\.exe)?")


def says(*command, cwd=None, **env):
    return subprocess.run(command, cwd=cwd, env=os.environ | env, check=True, stdout=subprocess.PIPE, text=True).stdout


def version(checkouts, trying=None):
    if trying:
        if not re.fullmatch(r"v\d+\.\d+\.\d+-[a-z0-9]+", trying):
            sys.exit(f"{trying}: a version for trying is one like v0.5.0-try")
        return trying
    found = set()
    for checkout in checkouts:
        if says("git", "status", "--porcelain", "--untracked-files=all", cwd=checkout):
            sys.exit(f"{checkout} has changes that aren't committed")
        if says("git", "rev-parse", "--is-shallow-repository", cwd=checkout).strip() != "false":
            sys.exit(f"{checkout} is a shallow clone, whose commits can't be counted")
        tags = re.findall(r"^v\d+\.\d+\.\d+$", says("git", "tag", "--points-at", "HEAD", cwd=checkout), re.M)
        if len(tags) != 1:
            sys.exit(f"{checkout} is at {len(tags)} version tags, not at one")
        found.add(tags[0])
    if len(found) != 1:
        sys.exit(f"the checkouts are at different versions: {', '.join(sorted(found))}")
    return found.pop()


def number(checkouts, of=None):
    commits = sum(int(says("git", "rev-list", "--count", "HEAD", cwd=checkout)) for checkout in checkouts)
    if of:
        return f"{of.removeprefix('v')} {commits}"
    described = subprocess.run(["git", "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*"], cwd=checkouts[0], capture_output=True, text=True)
    last = described.stdout.strip().removeprefix("v") or "0.1"
    heads = ".".join(says("git", "rev-parse", "--short=8", "HEAD", cwd=checkout).strip() for checkout in checkouts)
    return f"{last}.{commits}+{heads} {commits}"


def texts(folder):
    names = ("licen", "copying", "notice", "unlicen", "patents")
    files = [f for f in sorted(Path(folder).iterdir()) if f.is_file() and f.name.lower().startswith(names)]
    return [f.read_text(errors="replace") for f in files]


def named(licence, whose):
    """The text of a licence that a package only names."""
    if "MIT" in licence:
        return [f"Copyright (c) {whose}\n\n" + (HERE / "mit.txt").read_text()]
    if "apache" in licence.lower():
        return [(HERE / "apache-2.0.txt").read_text()]
    return []


def go(folder, package, platform):
    system, arch = platform.split("/")
    form = "{{with .Module}}{{if not .Main}}{{.Path}}\t{{if not .Replace}}{{.Version}}{{end}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}"
    modules = {}
    for line in filter(None, says("go", "list", "-deps", "-f", form, package, cwd=folder, GOOS=system, GOARCH=arch).splitlines()):
        path, number, root, at = line.split("\t")
        folders = modules.setdefault((path, number, root), set())
        # A folder inside of a module may be under another licence.
        folders.update(d for d in (Path(at), *Path(at).parents) if d.is_relative_to(root))
    for (path, number, _), folders in sorted(modules.items()):
        yield module(path, number, folders)
    yield "Go", texts(says("go", "env", "GOROOT", cwd=folder).strip())


def built(program):
    """The modules that a program says are in it: gomobile adds its own, and takes other versions than go.mod."""
    cache = says("go", "env", "GOMODCACHE").strip()
    for path, number in re.findall(r"^\tdep\t(\S+)\t(\S+)\th1:", says("go", "version", "-m", program), re.M):
        root = Path(cache, f"{escaped(path)}@{escaped(number)}")
        yield module(path, number, [root, *(f for f in root.rglob("*") if f.is_dir())])
    yield "Go", texts(says("go", "env", "GOROOT").strip())


def escaped(path):
    return re.sub("[A-Z]", lambda letter: "!" + letter.group().lower(), path)


def module(path, number, folders):
    found = [text for folder in sorted(folders) for text in texts(folder)]
    if any("GNU LESSER GENERAL PUBLIC LICENSE" in text for text in found):
        found.append((HERE / "gpl-3.0.txt").read_text())
    return f"{path} {number}, source: https://proxy.golang.org/{escaped(path)}/@v/{number}.zip" if number else path, found


def npm(folders):
    for folder in sorted(set(folders)):
        about = json.loads((folder / "package.json").read_text())
        whose = about.get("author") or "the authors"
        whose = whose.get("name") if isinstance(whose, dict) else whose
        yield f"{about['name']} {about['version']}", texts(folder) or named(about.get("license", ""), whose)


def bundled(source_map):
    """The folders of the npm packages that a bundle's source map names."""
    for source in json.loads(Path(source_map).read_text())["sources"]:
        found = re.match(r"(.*/node_modules/(?:@[^/]+/)?[^/]+)/", source)
        if found:
            yield Path(found.group(1))


def maven(names, others):
    for line in Path(names).read_text().splitlines():
        name, licence, whose = line.split("\t")
        if "-".join(name.split(":")[1:]) not in others:
            yield name, named(licence, whose)


def cargo(folder, target):
    packages = json.loads(says("cargo", "metadata", "--locked", "--format-version", "1", "--filter-platform", target, cwd=folder))["packages"]
    for crate in packages:
        if crate["source"]:
            whose = ", ".join(re.sub(" <.*", "", author) for author in crate["authors"]) or "the authors"
            yield f"{crate['name']} {crate['version']}, {crate['license']}", texts(Path(crate["manifest_path"]).parent) or named(crate["license"] or "", whose)
    rust = Path(says("rustc", "--print", "sysroot").strip(), "share/doc/rust")
    page = (rust / "COPYRIGHT-library.html").read_text()
    text = re.sub(r"\n\s*\n+", "\n\n", re.sub("<[^>]*>", "", re.sub("(?s)<(style|head).*?</\\1>", "", page)))
    yield "Rust's standard library", [text.replace("&lt;", "<").replace("&gt;", ">").replace("&quot;", '"').replace("&amp;", "&")]


def licences(options):
    found = [("thinkpol", [Path(file).read_text() for file in options.text])]
    found += [(name, [Path(file).read_text(encoding="utf-8-sig")]) for name, file in options.other]
    for program in options.go:
        found += go(*program)
    for program in options.built:
        found += built(program)
    for folder in options.npm:
        # The first line is the folder itself.
        found += npm(Path(line) for line in says("npm", "ls", "--omit=dev", "--all", "--parseable", cwd=folder).splitlines()[1:])
    for source_map in options.bundle:
        found += npm(bundled(source_map))
    for names in options.maven:
        found += maven(names, dict(options.other))
    for folder, target in options.cargo:
        found += cargo(folder, target)
    without = [name for name, all in found if not "".join(all).strip()]
    if without:
        sys.exit("no licence text: " + ", ".join(without))
    whose = {}
    for name, all in found:
        names = whose.setdefault("\n\n".join(dict.fromkeys(text.strip() for text in all)), [])
        if name not in names:
            names.append(name)
    first = "What is in this program, each with the licence that it is under. All of it is used unchanged."
    return ("\n\n" + "=" * 78 + "\n\n").join([first, *("\n".join(names) + "\n\n" + text for text, names in whose.items())]) + "\n"


def pack(archive, files):
    archive = Path(archive)
    folder = archive.name.removesuffix(".tar.gz").removesuffix(".zip")
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as packed:
            for file in map(Path, files):
                packed.write(file, f"{folder}/{file.name}")
        return

    def neutral(entry):
        entry.uid = entry.gid = 0
        entry.uname = entry.gname = ""
        entry.mode = 0o755 if entry.mode & 0o100 else 0o644
        return entry

    with tarfile.open(archive, "w:gz") as packed:
        for file in map(Path, files):
            packed.add(file, f"{folder}/{file.name}", filter=neutral)


def unpacked(file, into):
    """Unpacks a file, and what is packed in it, into a folder. What it unpacked, and the owners named there."""
    into.mkdir(parents=True)
    archives, owners = [file], set()
    safely = {"filter": "data"} if hasattr(tarfile, "data_filter") else {}
    if file.suffix == ".dmg":
        with tempfile.TemporaryDirectory() as at:
            says("hdiutil", "attach", "-nobrowse", "-readonly", "-mountpoint", at, str(file))
            try:
                shutil.copytree(at, into, symlinks=True, dirs_exist_ok=True, ignore=shutil.ignore_patterns(".Trashes", ".fseventsd"))
            finally:
                says("hdiutil", "detach", at)
    elif file.suffix == ".exe":
        # The setup has its files as one .tar.xz in it. Its code has the first six bytes too.
        data = file.read_bytes()
        start, xz = data.index(b"\xfd7zXZ\0\0\4"), lzma.LZMADecompressor()
        with tarfile.open(fileobj=io.BytesIO(xz.decompress(data[start:]))) as files:
            files.extractall(into, **safely)
            owners.update(owner for entry in files for owner in (entry.uname, entry.gname))
        (into / "the setup's own code").write_bytes(data[:start] + xz.unused_data)
    elif file.suffix in (".apk", ".zip"):
        with zipfile.ZipFile(file) as files:
            files.extractall(into)
    elif ".tar." in file.name:
        # Not by a Mac's tar, which would hide the ._ files that a Mac's tar adds.
        with tarfile.open(file) as files:
            files.extractall(into, **safely)
            owners.update(owner for entry in files for owner in (entry.uname, entry.gname))
    else:
        # macOS's tar reads a .deb too.
        says("tar", "-xf", str(file.resolve()), "-C", str(into))
        for part in into.glob("*.tar.*"):
            more = unpacked(part, into / part.name.split(".")[0])
            archives += more[0]
            owners |= more[1]
    return archives, owners


def check(folder, released, checkouts):
    folder = Path(folder)
    # /tmp is on every machine, a Mac's folder for the same is one user's.
    machine = {str(Path.home()), tempfile.gettempdir(), *(str(Path(checkout).resolve()) for checkout in checkouts)} - {"/tmp"}
    places = b"|".join(re.escape(name.encode(code)) for name in machine for code in ("utf-8", "utf-16-le"))
    user = rb"(?<![A-Za-z0-9])" + re.escape(getpass.getuser().encode()) + rb"(?![A-Za-z0-9])"
    own = re.compile(places + b"|" + user)
    # v0.5.0-try isn't v0.5.0.
    number = re.compile(b"|".join(re.escape(released.removeprefix("v").encode(code)) + b"(?!" + "-".encode(code) + b"[a-z0-9])" for code in ("utf-8", "utf-16-le")))
    wrong, sums = [], []
    (folder / "SHA256SUMS").unlink(missing_ok=True)
    files = sorted(folder.iterdir())
    for file in files:
        with tempfile.TemporaryDirectory() as at:
            archives, owners = unpacked(file, Path(at, "all"))
            everything = list(Path(at, "all").rglob("*"))
            inside = [f for f in everything if f.is_file() and not f.is_symlink()]
            names = {str(f.relative_to(at)) for f in everything} | {os.readlink(f) for f in everything if f.is_symlink()}
            wrong += [f"{file.name} names something of this machine: {name}" for name in sorted(names | owners) if own.search(name.encode())]
            wrong += [f"{file.name}: a Mac added {f.relative_to(at)}" for f in inside if f.name.startswith("._")]
            says_version = False
            for f in [file, *inside]:
                data, name = f.read_bytes(), f"{file.name}: {f.relative_to(at) if f != file else 'itself'}"
                # Compressed bytes have any short name in them sooner or later.
                for found in list(re.finditer(places if f in archives else own, data))[:3]:
                    around = data[max(0, found.start() - 60):found.end() + 60]
                    wrong.append(f"{name} has something of this machine in it: {around!r}")
                has = bool(number.search(data))
                says_version |= has
                if PROGRAMS.fullmatch(f.name) and not has:
                    wrong.append(f"{name} isn't of {released}")
            if not says_version:
                wrong.append(f"{file.name} doesn't say {released}")
            if not any(f.name in ("licences.txt", "copyright") and f.stat().st_size > 10_000 for f in inside):
                wrong.append(f"{file.name} has no licences in it")
        sums.append(f"{hashlib.sha256(file.read_bytes()).hexdigest()}  {file.name}\n")
    if wrong or not files:
        sys.exit("\n".join(wrong) or f"nothing in {folder}")
    (folder / "SHA256SUMS").write_text("".join(sums))
    for file in files:
        print(f"{file.stat().st_size / 1e6:7.1f} MB  {file}")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    one = commands.add_parser("version")
    one.add_argument("--try", dest="trying")
    one.add_argument("checkouts", nargs="+")
    one = commands.add_parser("number")
    one.add_argument("--version")
    one.add_argument("checkouts", nargs="+")
    one = commands.add_parser("licences")
    for name, count in {"text": None, "other": 2, "go": 3, "built": None, "npm": None, "bundle": None, "maven": None, "cargo": 2}.items():
        one.add_argument(f"--{name}", action="append", nargs=count, default=[])
    one = commands.add_parser("pack")
    one.add_argument("archive")
    one.add_argument("files", nargs="+")
    one = commands.add_parser("check")
    one.add_argument("folder")
    one.add_argument("version")
    one.add_argument("checkouts", nargs="+")
    options = parser.parse_args()
    if options.command == "version":
        print(version(options.checkouts, options.trying))
    elif options.command == "number":
        print(number(options.checkouts, options.version))
    elif options.command == "licences":
        sys.stdout.write(licences(options))
    elif options.command == "pack":
        pack(options.archive, options.files)
    else:
        check(options.folder, options.version, options.checkouts)


if __name__ == "__main__":
    main()
