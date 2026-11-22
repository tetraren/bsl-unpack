"""Prepare the pinned Saby kernel in an empty build directory."""
import argparse
import hashlib
from pathlib import Path
from tempfile import TemporaryDirectory
from zipfile import ZipFile


WHEEL_SHA256 = "39c27b04273cc1f04cc65d9107999ac7f4a9e69c77fd1386b9d3d98496929169"

def patch_module(target, name, changes):
    path = target / "v8unpack" / name
    code = path.read_text(encoding="utf-8")
    for original, replacement in changes:
        if code.count(original) != 1:
            raise ValueError(f"Неожиданное содержимое {name}")
        code = code.replace(original, replacement)
    path.write_text(code, encoding="utf-8", newline="\n")


def prepare(wheel, target):
    if target.exists():
        raise FileExistsError(target)
    target.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=target.parent) as scratch:
        staged = Path(scratch) / "kernel"
        prepare_files(wheel, staged)
        staged.rename(target)


def prepare_files(wheel, target):
    with wheel.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != WHEEL_SHA256:
            raise ValueError("Требуется официальный wheel v8unpack 1.2.15")
        source.seek(0)
        with ZipFile(source) as archive:
            target.mkdir(parents=True, exist_ok=False)
            archive.extractall(target)
    patch_module(target, "index.py", [
        (r"detail=f'{path}\{file_name}',", r"detail=f'{path}\\{file_name}',"),
    ])
    patch_module(target, "MetaObject/__init__.py", [
        (r"re.compile('^[^.]+\.json$')", r"re.compile(r'^[^.]+\.json$')"),
    ])
    patch_module(target, "decoder.py", [
        ("if obj_version.startswith('803'):", "if obj_version.startswith('803') or obj_version == '80501':")
    ])
    # TOC entries and block links are relative to each member of a compound CF.
    patch_module(target, "container_doc.py", [
        ("self.container.file.seek(offset)", "self.container.file.seek(self.container.offset + offset)"),
        ("offset = self.container.file.tell()", "offset = self.container.file.tell() - self.container.offset"),
        ("        if max_data_length is None:",
         "        self.container.size = max(self.container.size, offset + header_size + current_block_size)\n\n        if max_data_length is None:"),
    ])
    patch_module(target, "container.py", [
        ("doc.write_block(f, doc_size=doc_size, offset=self.header_size)",
         "doc.write_block(f, doc_size=doc_size, offset=self.header_size, min_block_size=self.index_block_size)"),
        ("next_block_offset = file_size(self.file)", "next_block_offset = file_size(self.file) - self.offset"),
        ("for i in range(1, total_blocks):", "for i in range(1, total_blocks - 1):"),
        ("                self.add_file(tmp2,", "                    self.add_file(tmp2,"),
        ("        self.size += self.header_size + doc.full_size", ""),
        ("            self.size += doc.full_size\n            fmt =", "            fmt ="),
        ("            self.size += doc.full_size\n\n            inner_file", "\n            inner_file"),
    ])
    # A structurally valid regenerated preamble can make Designer load its
    # compatibility configuration instead of the following 64-bit member.
    (target / "v8unpack" / "bsl_preamble.py").write_bytes(Path(__file__).with_name("preamble.py").read_bytes())
    patch_module(target, "container_reader.py", [
        ("container_index = 0", "container_index = 0\n        prefix_size = 0"),
        ("container.read(f, offset)", "container.read(f, offset)\n                if container_index == 1:\n                    prefix_size = offset"),
        ("except EOFError:\n                return", "except EOFError:\n                return prefix_size"),
    ])
    patch_module(target, "v8unpack.py", [
        ("from . import helper", "from . import helper, bsl_preamble"),
        ("        container_extract(in_filename,", "        prefix_size = container_extract(in_filename,"),
        ("            OrganizerFile.unpack(dir_stage3, out_dir_name, pool=pool, index=index)",
         "            OrganizerFile.unpack(dir_stage3, out_dir_name, pool=pool, index=index)\n        bsl_preamble.save_prefix(in_filename, prefix_size, out_dir_name)"),
        ("container_build(dir_stage0, out_file_name, True)", "container_build(dir_stage0, out_file_name, True, source_tree=in_dir_name)"),
    ])
    # Stop workers before releasing their temporary directory on an error.
    for next_function in ("build(", "build_all("):
        tail = "        raise ExtException(parent=err) from None\n\n\ndef " + next_function
        patch_module(target, "v8unpack.py", [
            (tail, "        if 'pool' in locals():\n            pool.terminate()\n            pool.join()\n" + tail),
        ])
    patch_module(target, "container_writer.py", [
        ("from . import helper", "from . import helper, bsl_preamble"),
        ("def build(src_dir, filename, nested=False):", "def build(src_dir, filename, nested=False, *, source_tree=None):"),
        ("        container = Container()\n        container.build(f, _src_dir, nested, offset=0)",
         "        if containers_count == 2 and source_tree is not None:\n            bsl_preamble.write_prefix(source_tree, f)\n        else:\n            Container().build(f, _src_dir, nested, offset=0)"),
    ])
    patch_module(target, "MetaDataObject/CommonPicture.py", [
        ("        except FileNotFoundError:\n            pass",
         "        except FileNotFoundError as exc:\n"
         "            info = self.header.get('info')\n"
         "            if info and info[0][2] and info[0][2][0] and info[0][2][0][0]:\n"
         "                raise FileNotFoundError(f'Отсутствует ресурс {self.header[\"name\"]}: {file_name}.{extension}') from exc\n"
         "            if info:\n"
         "                name = self.header['uuid'] + '.0'\n"
         "                helper.brace_file_write(info, dest_dir, name)\n"
         "                self.file_list.append(name)"),
    ])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("wheel", type=Path)
    parser.add_argument("target", type=Path)
    args = parser.parse_args()
    prepare(args.wheel, args.target)
