import getpass, random, re, subprocess, tarfile, tempfile, unittest
from pathlib import Path
from unittest import mock

import files


def git(folder, *arguments):
    who = ("-c", "user.name=a", "-c", "user.email=a@example.net", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false")
    return subprocess.run(("git", *who, *arguments), cwd=folder, check=True, capture_output=True, text=True).stdout.strip()


class Checkouts(unittest.TestCase):
    def setUp(self):
        at = tempfile.TemporaryDirectory()
        self.addCleanup(at.cleanup)
        self.at = Path(at.name)
        self.one, self.two = self.checkout("one"), self.checkout("two")

    def checkout(self, name):
        folder = self.at / name
        folder.mkdir()
        git(folder, "init", "-q")
        self.commit(folder)
        return folder

    def commit(self, folder):
        git(folder, "commit", "-q", "--allow-empty", "-m", "a")

    def refused(self, *checkouts):
        with self.assertRaises(SystemExit):
            files.version(checkouts)

    def test_only_clean_checkouts_at_one_and_the_same_tag_make_a_release(self):
        self.refused(self.one)
        git(self.one, "tag", "v0.5.0")
        self.assertEqual(files.version([self.one]), "v0.5.0")
        self.refused(self.one, self.two)
        git(self.two, "tag", "v0.6.0")
        self.refused(self.one, self.two)
        git(self.two, "tag", "-d", "v0.6.0")
        git(self.two, "tag", "v0.5.0")
        self.assertEqual(files.version([self.one, self.two]), "v0.5.0")
        (self.two / "new").write_text("not in git")
        self.refused(self.one, self.two)
        (self.two / "new").unlink()
        git(self.at, "clone", "-q", "--depth", "1", self.one.as_uri(), "shallow")
        self.refused(self.at / "shallow")
        git(self.one, "tag", "v0.5.1")
        self.refused(self.one)
        git(self.one, "tag", "-d", "v0.5.1")
        self.commit(self.one)
        self.refused(self.one)

    def test_a_version_for_trying_never_looks_like_a_releases(self):
        self.assertEqual(files.version([self.one], "v0.5.0-try"), "v0.5.0-try")
        with self.assertRaises(SystemExit):
            files.version([self.one], "v0.5.0")

    def test_a_build_without_a_tag_is_newer_than_the_release_before_it(self):
        def number(*of):
            name, commits = files.number([self.one, self.two], *of).split()
            return [int(part) for part in name.split("+")[0].split(".")], int(commits)

        seen = [number()]
        self.commit(self.two)
        seen.append(number())
        git(self.one, "tag", "v0.5.0")
        seen.append(number("v0.5.0"))
        for folder in (self.two, self.one, self.two):
            self.commit(folder)
            seen.append(number())
        git(self.one, "tag", "v0.5.1")
        seen.append(number("v0.5.1"))
        names = [name for name, _ in seen]
        self.assertEqual(names, sorted(names))
        self.assertEqual(len(names), len({tuple(name) for name in names}))
        commits = [commits for _, commits in seen]
        self.assertEqual(commits, sorted(commits))


class Check(unittest.TestCase):
    def setUp(self):
        at = tempfile.TemporaryDirectory()
        self.addCleanup(at.cleanup)
        self.at = Path(at.name)
        (self.at / "dist").mkdir()

    def packed(self, archive, program=b"v0.5.0", licences="a licence\n" * 2000, more=()):
        (self.at / "thinkpol").write_bytes(b"\x7fELF " + program)
        (self.at / "licences.txt").write_text(licences)
        files.pack(self.at / "dist" / archive, [self.at / "thinkpol", self.at / "licences.txt", *more])

    def check(self):
        files.check(self.at / "dist", "v0.5.0", [self.at / "checkout"])

    def test_writes_the_sums_of_what_is_in_order(self):
        self.packed("one.tar.gz")
        self.packed("two.zip")
        self.check()
        subprocess.run(["shasum", "-a", "256", "-c", "SHA256SUMS"], cwd=self.at / "dist", check=True, capture_output=True)

    def test_a_users_name_among_compressed_bytes_is_chance(self):
        digits = bytes(random.Random(1).choices(b"01", k=200_000)) # nothing that is packed has the name
        for archive in ("one.tar.gz", "two.zip"):
            with self.subTest(archive):
                self.packed(archive, program=b"v0.5.0 " + digits)
                name = re.search(rb"(?<![A-Za-z0-9])[a-z]{2}(?![A-Za-z0-9])", (self.at / "dist" / archive).read_bytes())
                with mock.patch.object(getpass, "getuser", return_value=name.group().decode()):
                    self.check()
                (self.at / "dist" / archive).unlink()

    def test_refuses_the_user_as_an_owner(self):
        self.packed("one.tar.gz")
        for whose in ("uname", "gname"):
            with self.subTest(whose), mock.patch.object(getpass, "getuser", return_value="somebody"):
                with tarfile.open(self.at / "dist/one.tar.gz", "w:gz") as packed:
                    for file in ("thinkpol", "licences.txt"):
                        entry = tarfile.TarInfo(file)
                        entry.size = (self.at / file).stat().st_size
                        setattr(entry, whose, "somebody")
                        with open(self.at / file, "rb") as data:
                            packed.addfile(entry, data)
                with self.assertRaises(SystemExit):
                    self.check()

    def test_refuses(self):
        beside = self.at / "._thinkpol"
        beside.write_bytes(b"what a Mac's tar adds")
        home, user = str(Path.home()).encode(), getpass.getuser().encode()
        named = self.at / f"by {user.decode()}.txt"
        named.write_bytes(b"")
        for why, wrong in {
            "the home folder": {"program": b"v0.5.0 " + home + b"/x"},
            "the home folder, as Windows writes": {"program": b"v0.5.0 " + home.decode().encode("utf-16-le")},
            "the user's name": {"program": b"v0.5.0 (" + user + b")"},
            "the user's name, as a file's": {"more": [named]},
            "the checkout": {"program": b"v0.5.0 " + str((self.at / "checkout").resolve()).encode()},
            "another version": {"program": b"v0.4.0"},
            "a version for trying": {"program": b"v0.5.0-try"},
            "no licences": {"licences": ""},
            "a Mac's file beside it": {"more": [beside]},
        }.items():
            for archive in ("one.tar.gz", "one.zip"):
                with self.subTest(why, archive=archive):
                    for old in (self.at / "dist").iterdir():
                        old.unlink()
                    self.packed(archive, **wrong)
                    with self.assertRaises(SystemExit):
                        self.check()
                    self.assertFalse((self.at / "dist/SHA256SUMS").exists())


unittest.main()
