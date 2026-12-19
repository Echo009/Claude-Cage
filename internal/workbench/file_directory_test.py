import base64
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

import file_directory as files


def encoded(path):
    return files.encode(os.fsencode(path))


@unittest.skipUnless(sys.platform == "linux", "the guest is Linux")
class FileDirectoryTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.transfer = self.root / "transfer"
        self.dst = self.root / "target"
        self.dst.mkdir()

    def call(self, action="list", **kw):
        return files.run(dict(action=action, projects=[], transfer=files.mount_key(os.fsencode(self.transfer)), **kw))

    def listing(self, directory=None, **kw):
        return self.call(directory=encoded(directory or self.root), **kw)

    def selection(self, item):
        entry = next(e for e in self.listing(item.parent)["entries"] if e["name"] == encoded(item.name))
        return dict(source=encoded(item), source_stamp=entry.get("stamp", ""))

    def destination(self, directory):
        return dict(directory=encoded(directory), directory_stamp=self.listing(directory)["stamp"])

    def test_filenames_sort_paging_and_search(self):
        for n in range(224):
            (self.root / ("Row %03d" % n)).write_bytes(b"x" * (n % 9))
        for sort in ("name", "size", "modified"):
            for desc in (False, True):
                rows, cursor = [], ""
                while True:
                    page = self.listing(sort=sort, desc=desc, query="rOw", cursor=cursor)
                    rows.extend(page["entries"])
                    self.assertLessEqual(len(page["entries"]), 100)
                    cursor = page["cursor"]
                    if not cursor:
                        break
                self.assertEqual(len(set(e["name"] for e in rows)), 224)
                self.assertEqual(len(rows), 224)
                keys = [base64.b64decode(e["name"]) if sort == "name" else e[sort] for e in rows]
                self.assertEqual(keys, sorted(keys, reverse=desc))

    def test_operate_on_original_bytes_and_no_clobber(self):
        source = self.root / os.fsdecode(b"raw\xfe\n' name")
        source.write_bytes(b"original")
        self.call("mkdir", name="新 建目录", **self.destination(self.dst))
        choice = self.selection(source)
        self.call("copy", **choice, **self.destination(self.dst))
        self.call("copy", **choice, **self.destination(self.dst))
        self.assertEqual((self.dst / source.name).read_bytes(), b"original")
        self.assertEqual((self.dst / (source.name+" (2)")).read_bytes(), b"original")
        existing = self.root / "existing"
        existing.write_bytes(b"keep")
        with self.assertRaises(FileExistsError):
            self.call("rename", name="existing", **choice)
        self.assertEqual(existing.read_bytes(), b"keep")
        name = "重命名 ' test.txt"
        self.call("rename", name=name, **choice)
        self.assertEqual((self.root / name).read_bytes(), b"original")

    def test_directory_copy_and_aliases(self):
        folder = self.root / "folder"
        nested = folder / "nested"
        nested.mkdir(parents=True)
        (nested / "file").write_text("hello")
        choice = self.selection(folder)
        with self.assertRaises(ValueError):
            self.call("copy", **choice, **self.destination(nested))
        self.assertFalse((nested / "folder").exists())
        self.call("copy", **choice, **self.destination(self.dst))
        self.assertEqual((self.dst / "folder/nested/file").read_text(), "hello")
        with self.assertRaises(PermissionError):
            self.call("copy", **choice, **self.destination(self.dst), source_mount="/unmounted")

    def test_block_links_special_files_and_root_replacement(self):
        file = self.root / "file"
        file.write_text("keep")
        stale = self.selection(file)
        file.rename(self.root / "old")
        file.write_text("replacement")
        with self.assertRaises(FileNotFoundError):
            self.call("rename", name="changed", **stale)
        link = self.root / "link"
        link.symlink_to(file)
        fifo = self.root / "pipe"
        os.mkfifo(fifo)
        for item in (link, fifo):
            with self.assertRaises(PermissionError):
                self.call("copy", **self.selection(item), **self.destination(self.dst))
        target = self.destination(self.dst)
        self.dst.rename(self.root / "previous")
        self.dst.mkdir()
        with self.assertRaises(FileNotFoundError):
            self.call("mkdir", name="wrong", **target)
        self.assertFalse((self.dst / "wrong").exists())

    def test_mounts_are_not_paths_or_implied_grants(self):
        self.transfer.mkdir()
        downloads = self.transfer / "Downloads"
        downloads.mkdir()
        request = dict(projects=[files.mount_key(os.fsencode(self.dst))], transfer=files.mount_key(os.fsencode(self.transfer)))
        table = {b"/": (1, b"ext4", False), os.fsencode(self.dst): (2, b"tmpfs", False)}
        self.assertEqual(files.shares(request, table), {})
        table[os.fsencode(self.dst)] = (3, b"fuse.sshfs", True)
        table[os.fsencode(self.transfer)] = (4, b"fuse.sshfs", False)
        roots = files.shares(request, table)
        self.assertEqual(set(roots), {os.fsencode(self.dst), os.fsencode(downloads)})
        nested = os.fsencode(self.dst / "other")
        table[nested] = (5, b"ext4", False)
        self.assertEqual(files.mounted_path(nested + b"/file", table, roots), b"")
        with patch.object(files, "mount_id", return_value=3), self.assertRaises(PermissionError):
            files.require_location(os.fsencode(self.dst), 0, str(self.dst), table, roots, write=True)
        downloads.rmdir()
        downloads.symlink_to(self.root)
        self.assertNotIn(os.fsencode(downloads), files.shares(request, table))

    def test_shared_copy_can_only_stage_the_preselected_name(self):
        source = self.root / "source.txt"
        source.write_bytes(b"contents")
        dest = os.fsencode(self.dst)
        table = files.mounts()
        mid, _, _ = table[files.location(dest, table)]
        table[dest] = (mid, b"fuse.sshfs", False)
        command = dict(action="copy", projects=[files.mount_key(dest)], transfer="", mount=str(self.dst),
                       **self.selection(source), **self.destination(self.dst))
        with patch.object(files, "mounts", return_value=table):
            for invalid in ("source.txt", "../name", ".cage-name.part"):
                with self.assertRaises(ValueError):
                    files.run(dict(command, partial=invalid))
            self.assertFalse(list(self.dst.iterdir()))
            partial = ".cage-" + "a" * 32 + ".part"
            result = files.run(dict(command, partial=partial))
            self.assertEqual(result, {"created": encoded(self.dst / partial)})
            self.assertEqual((self.dst / partial).read_bytes(), b"contents")
            self.assertFalse((self.dst / source.name).exists())
            with self.assertRaises(FileExistsError):
                files.run(dict(command, partial=partial))

    def test_transfer_downloads_are_readonly(self):
        downloads = self.transfer / "Downloads"
        downloads.mkdir(parents=True)
        table = files.mounts()
        mount = os.fsencode(self.transfer)
        mid, _, _ = table[files.location(mount, table)]
        table[mount] = (mid, b"virtiofs", False)
        with patch.object(files, "mounts", return_value=table):
            result = self.listing(downloads)
            self.assertTrue(result["readonly"])
            self.assertEqual(result["mount"], str(downloads))
            with self.assertRaises(PermissionError):
                self.call("mkdir", name="test", mount=str(downloads), **self.destination(downloads))

    def test_interrupted_copy_keeps_original_and_never_merges(self):
        file = self.root / "test"
        file.write_text("source")
        (self.dst / "test").write_text("untouched")
        with patch.object(files.shutil, "copyfileobj", side_effect=OSError()), self.assertRaises(OSError):
            self.call("copy", **self.selection(file), **self.destination(self.dst))
        self.assertEqual(file.read_text(), "source")
        self.assertEqual((self.dst / "test").read_text(), "untouched")
        leftovers = [p for p in self.dst.iterdir() if p.name != "test"]
        self.assertTrue(all(p.name.endswith(".part") for p in leftovers))

    def test_copy_rejects_a_replaced_staging_entry(self):
        file = self.root / "test"
        file.write_text("source")
        copy = files.copy_item

        def replace(*args):
            result = copy(*args)
            partial, = self.dst.iterdir()
            partial.rename(self.dst / "moved")
            partial.write_text("replacement")
            return result

        with patch.object(files, "copy_item", side_effect=replace), self.assertRaises(FileNotFoundError):
            self.call("copy", **self.selection(file), **self.destination(self.dst))
        self.assertFalse((self.dst / file.name).exists())
        self.assertEqual((self.dst / "moved").read_text(), "source")

    def test_rejected_child_never_appears_as_a_complete_copy(self):
        source = self.root / "album"
        source.mkdir()
        (source / "notes").write_text("keep")
        (source / "link").symlink_to(self.root)
        with self.assertRaises(PermissionError):
            self.call("copy", **self.selection(source), **self.destination(self.dst))
        self.assertFalse((self.dst / source.name).exists())
        self.assertTrue(all(p.name.endswith(".part") for p in self.dst.iterdir()))

    def test_nested_mount_blocks_rename_and_copy(self):
        source = self.root / "parent"
        source.mkdir()
        item = self.selection(source)
        target = self.destination(self.dst)
        table = files.mounts()
        table[os.fsencode(source / "mounted")] = (123, b"tmpfs", False)
        with patch.object(files, "mounts", return_value=table):
            for action in ("rename", "check_rename"):
                with self.assertRaises(PermissionError):
                    self.call(action, name="renamed", **item)
            with self.assertRaises(PermissionError):
                self.call("copy", **item, **target)
        self.assertTrue(source.is_dir())
        self.assertFalse(any(self.dst.iterdir()))

    def test_deep_destination_rejected_before_creation(self):
        source = self.root / "item"
        source.write_text("keep")
        choice = self.selection(source)
        destination = self.destination(self.dst)
        with patch.object(files, "PATH_LIMIT", len(os.fsencode(self.dst)) + 5):
            with self.assertRaises(ValueError):
                self.call("mkdir", name="name", **destination)
            with self.assertRaises(ValueError):
                self.call("copy", **choice, **destination)
        self.assertFalse(any(self.dst.iterdir()))


if __name__ == "__main__":
    unittest.main()
