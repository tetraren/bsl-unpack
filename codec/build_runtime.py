"""Assemble the private portable Windows x64 codec from pinned release archives."""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile
from tempfile import TemporaryDirectory
from prepare_saby import prepare

ENGINE_SOURCE_SHA256 = "afc50b77636fc5670f3bb58b77260076fbc0ec901ac3018a60c59a74160d8ab2"

ARCHIVES={
 "python-3.12.10-embed-amd64.zip":"4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3",
 "tqdm-4.67.1-py3-none-any.whl":"26445eca388f82e72884e0d580d5464cd801a3ea01e63e5601bdff9ba6a48de2",
 "colorama-0.4.6-py2.py3-none-any.whl":"4f1d9991f5acc0ca119f9d443620b77f9d6b33703e51011c16baf57afb285fc6",
 "ibcmd-rs-0.4.1.zip":"c72a7104df54d574043cefaFD099a005f2e257df581d769fb1b894a2efa09212".lower()
}

def build_engine(source_archive, scratch, cargo):
    with source_archive.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != ENGINE_SOURCE_SHA256:
            raise ValueError("Требуется исходный ZIP тега ibcmd-rs v0.4.1")
        source.seek(0)
        with ZipFile(source) as archive:
            archive.extractall(scratch)
    source = scratch / "ibcmd-rs-0.4.1"
    patches = sorted(Path(__file__).resolve().parent.glob("ibcmd-rs-0.4.1-*.patch"))
    subprocess.run(["git", "apply", *patches], cwd=source, check=True)
    target = Path(os.environ.get("CARGO_TARGET_DIR", scratch / "engine-target")).resolve()
    subprocess.run([cargo, "build", "--locked", "--release", "--bin", "ibcmd-rs",
                    "--target-dir", target], cwd=source, check=True)
    return target / "release" / "ibcmd-rs.exe"


def build(archives,engine,engine_source,target,cargo):
    target.parent.mkdir(exist_ok=True,parents=True)
    with TemporaryDirectory(dir=target.parent) as scratch:
        stage=Path(scratch)/"codec"
        stage.mkdir()
        prepare(archives/"v8unpack-1.2.15-py3-none-any.whl",stage/"packages")
        for name,digest in ARCHIVES.items():
            archive=engine if name.startswith("ibcmd") else archives/name
            with archive.open("rb") as src:
                if hashlib.file_digest(src,"sha256").hexdigest()!=digest:
                    raise ValueError("SHA-256: "+name)
                with ZipFile(src) as z:
                    if name.startswith("ibcmd"):
                        z.extractall(Path(scratch)/"engine")
                        p=next((Path(scratch)/"engine").rglob("ibcmd-rs.exe"))
                        shutil.copytree(p.parent,stage/"engine")
                    else:
                        z.extractall(stage/"packages" if name.endswith(".whl") else stage)
        (stage/"python312._pth").write_text("python312.zip\n.\npackages\n")
        for script in ("xml_codec","storage","forms851"):
            shutil.copyfile(Path(__file__).with_name(script+".py"),stage/(script+".py"))
        executable = build_engine(engine_source, Path(scratch).resolve(), cargo)
        shutil.copyfile(executable, stage / "engine" / "ibcmd-rs.exe")
        shutil.copytree(stage,target,dirs_exist_ok=True)

if __name__=="__main__":
    ap=argparse.ArgumentParser()
    for name in ("archives","engine","engine_source","target"):
        ap.add_argument(name,type=Path)
    ap.add_argument("--cargo", default="cargo")
    args=ap.parse_args()
    build(args.archives,args.engine,args.engine_source,args.target,args.cargo)
