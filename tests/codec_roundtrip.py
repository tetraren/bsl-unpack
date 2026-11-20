"""Integration test on the two paired fixtures, with independent native and structural checks."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
from tempfile import TemporaryDirectory, mkdtemp


def check_missing_resource(tree, lab, pack):
    source = tree / "CommonPicture/pony/CommonPicture.bin"
    saved = lab / "withheld-picture.bin"
    target = lab / "missing-picture.cf"
    original = b"previous accepted output"
    target.write_bytes(original)
    source.rename(saved)
    try:
        with TemporaryDirectory(dir=lab / "tmp") as stages:
            try:
                pack(tree, target, stages, replace=True)
            except Exception as err:
                if "CommonPicture.bin" not in str(err) or target.read_bytes() != original:
                    raise
            else:
                raise AssertionError("Сборка прошла при отсутствующей обязательной картинке")
    finally:
        saved.rename(source)


def compare_tree(expected, actual, overrides):
    def inventory(root):
        return {p.relative_to(root) for p in root.rglob("*") if p.is_file()}

    paths = inventory(expected)
    if paths != inventory(actual):
        raise ValueError(f"Различия состава {expected.name}: {paths ^ inventory(actual)}")
    for path in sorted(paths):
        old, new = overrides.get(path, expected / path), actual / path
        if path == Path("ConfigDumpInfo.xml"):
            normalize = lambda p: re.sub(b'(?<= configVersion=")[^"]*', b"", p.read_bytes())
            match = normalize(old) == normalize(new)
        else:
            with old.open("rb") as a, new.open("rb") as b:
                match = hashlib.file_digest(a, "sha256").digest() == hashlib.file_digest(b, "sha256").digest()
        if not match:
            raise ValueError(f"Различается {path}")
    return len(paths)


def roundtrip_assets(tree, fixture, lab, edit):
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "codec"))
    from assets import identify
    from pictures import apply_flags, render
    overrides = {}
    for source in tree.rglob("*"):
        if not source.is_file():
            continue
        asset = identify(PurePosixPath(source.relative_to(tree).as_posix()), lambda: source.open("rb"))
        if asset is None:
            continue
        relative = Path(asset.destination)
        projected = lab / "asset-check" / fixture.name / relative
        projected.parent.mkdir(parents=True, exist_ok=True)
        with source.open("rb") as src, projected.open("xb") as dst:
            asset.write_project_bytes(src, dst)
        with projected.open("rb") as src, (fixture / relative).open("rb") as ref:
            if hashlib.file_digest(src,"sha256").digest() != hashlib.file_digest(ref,"sha256").digest():
                raise ValueError(f"Различаются исходные байты {relative}")
        if edit and asset.is_module and relative.name == "ObjectModule.bsl":
            with projected.open("ab") as dst:
                dst.write(b"\r\n// BSL Unpack acceptance\r\n")
            overrides[relative] = projected
        elif edit and not asset.is_module and fixture.name == "TestBSL":
            replacement = fixture.parent / "TestBSLext/CommonPictures/ext_pony/Ext/Picture/Picture.png"
            overrides[relative] = replacement
        if not asset.is_module:
            metadata = source.with_name("CommonPicture.json")
            meta = json.loads(metadata.read_text(encoding="utf-8"))
            uuid = json.loads(source.with_name("CommonPicture.id.json").read_text(encoding="utf-8"))["uuid"]
            obj_relative = relative.parents[2].with_suffix(".xml")
            resource_relative = relative.parents[1] / "Picture.xml"
            payloads = []
            for rel, content in zip((obj_relative, resource_relative), render(meta, uuid)):
                if content != (fixture / rel).read_bytes():
                    raise ValueError(f"Описание картинки расходится с выгрузкой платформы: {rel}")
                if edit and fixture.name == "TestBSL":
                    content = content.replace(b">false<", b">true<")
                    dest = lab / "asset-check" / fixture.name / rel
                    dest.write_bytes(content)
                    overrides[rel] = dest
                payloads.append(content)
            meta = apply_flags(meta, uuid, *payloads)
            metadata.write_text(json.dumps(meta, ensure_ascii=False, indent=2), encoding="utf-8")
        with overrides.get(relative,projected).open("rb") as src, source.open("wb") as dst:
            asset.write_saby_bytes(src, dst)
    if edit and fixture.name=="TestBSL" and len(overrides)!=4:
        raise ValueError("Ожидались правки модуля, PNG и двух его XML-описаний")
    return overrides


def run(kernel, platform, verifier, lab, fixtures, edit):
    sys.path.insert(0, str(kernel))
    from v8unpack import extract
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "codec"))
    from packing import pack

    temp = lab / "tmp"
    temp.mkdir()
    for key in ("TMP", "TEMP", "TMPDIR"):
        os.environ[key] = str(temp)
    for var, directory in (("USERPROFILE", "profile"), ("APPDATA", "profile/AppData/Roaming"),
                           ("LOCALAPPDATA", "profile/AppData/Local")):
        target = lab / directory
        target.mkdir(parents=True, exist_ok=True)
        os.environ[var] = str(target)

    def ibcmd(label, *args):
        log = lab / (label + ".log")
        with log.open("wb") as output:
            subprocess.run([str(platform), *map(str, args), "--data=" + str(lab / "server-data"),
                            "--db-path=" + str(lab / "infobase")], cwd=lab, check=True, timeout=120,
                           stdout=output, stderr=subprocess.STDOUT, creationflags=subprocess.CREATE_NO_WINDOW)

    inputs = ("TestBSL.cf", "TestBSLext.cfe")
    overrides = {}
    for item in inputs:
        tree = lab / (item + "-tree")
        with TemporaryDirectory(dir=temp) as stages:
            extract(str(fixtures / item), str(tree), temp_dir=stages, processes=1)
        overrides[item] = roundtrip_assets(tree, fixtures / Path(item).stem, lab, edit)
        if item.endswith(".cf"):
            check_missing_resource(tree, lab, pack)
        with TemporaryDirectory(dir=temp) as stages:
            pack(tree, lab / item, stages)
        if verifier:
            with (lab / (item + ".verify.json")).open("w", encoding="utf-8") as report:
                subprocess.run([str(verifier), "cf", "verify", str(lab / item)], cwd=lab, stdout=report,
                               check=True, timeout=120)
            report = json.loads((lab / (item + ".verify.json")).read_text(encoding="utf-8"))
            if not report.get("ok"):
                raise ValueError(f"Ошибка проверки структуры {item}")

    ibcmd("create", "infobase", "create", "--create-database")
    ibcmd("load-cf", "config", "load", lab / inputs[0])
    ibcmd("apply-cf", "config", "apply", "--force")
    ibcmd("load-cfe", "config", "load", "--extension=TestBSLext", lab / inputs[1])
    ibcmd("check-cfe", "config", "check", "--extension=TestBSLext")
    ibcmd("apply-cfe", "config", "apply", "--extension=TestBSLext", "--force")
    for item in inputs:
        name = Path(item).stem
        target = lab / (name + "-xml")
        target.mkdir()
        extension = ["--extension=" + name] if item.endswith(".cfe") else []
        ibcmd(name, "config", "export", *extension, target)
        count = compare_tree(fixtures / name, target, overrides[item])
        print(f"{item}: {count} файлов, проверены структура, содержимое и загрузка платформой")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kernel", type=Path, required=True, help="Результат prepare_saby.py")
    parser.add_argument("--platform", type=Path, required=True, help="Штатный ibcmd.exe тестового стенда")
    parser.add_argument("--ibcmd-rs", type=Path, help="Дополнительная структурная проверка")
    parser.add_argument("--edit-assets",action="store_true",help="Проверить замену PNG и изменение BSL")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[2]
    work = root / ".work"
    work.mkdir(exist_ok=True)
    lab = Path(mkdtemp(dir=work, prefix="codec-test-"))
    print(f"Результаты {lab}", flush=True)
    run(args.kernel.resolve(), args.platform.resolve(), args.ibcmd_rs.resolve() if args.ibcmd_rs else None,
        lab, root / "examples", args.edit_assets)
