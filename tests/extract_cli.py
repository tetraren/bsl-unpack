"""Verify selective CF/CFE export uses the normal XML and asset writers."""
import argparse
import json
from pathlib import Path
import subprocess
from tempfile import mkdtemp

ROOT = Path(__file__).absolute().parents[2]


def run(cli, lab):
    examples = ROOT / "examples"
    cases = {
        "TestBSL.cf": [
            "Configuration.xml",
            "Documents/Поступление/Ext/ObjectModule.bsl",
            "Documents/Поступление/Forms/ФормаДокумента.xml",
            "Documents/Поступление/Forms/ФормаДокумента/Ext/Form.xml",
            "CommonPictures/pony/Ext/Picture/Picture.png",
        ],
        "TestBSLext.cfe": [
            "Configuration.xml",
            "Documents/Поступление/Forms/ФормаДокумента/Ext/Form.xml",
        ],
    }
    for container, files in cases.items():
        name = Path(container).stem
        target = lab / name
        command = [cli, "extract", examples / container, target, *files, "--json-progress"]
        result = subprocess.run(command, cwd=lab, capture_output=True, encoding="utf-8", timeout=90)
        assert result.returncode == 0, result.stderr
        assert json.loads(result.stdout.splitlines()[-1])["files"] == len(files)
        assert {file.relative_to(target).as_posix() for file in target.rglob("*") if file.is_file()} == set(files)
        for file in files:
            assert (target / file).read_bytes() == (examples / name / file).read_bytes(), file

        repeated = subprocess.run(command, cwd=lab, capture_output=True, timeout=30)
        assert repeated.returncode == 2, repeated.stderr
        assert (target / files[0]).is_file()

    for relative in ("missing.xml", "../outside.xml", "X:/outside.xml", "Folder/NUL.xml"):
        target = lab / "invalid"
        result = subprocess.run([cli, "extract", examples / "TestBSL.cf", target, relative],
                                cwd=lab, capture_output=True, timeout=30)
        assert result.returncode == 3 and result.stderr, (relative, result.returncode)
        assert not target.exists()
    assert not list(lab.rglob("*.db"))
    print("Selective export passed for CF, CFE, a module, a picture and invalid paths.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cli", type=Path, default=ROOT / "BSLunpack/dist/bslunpack.exe")
    args = parser.parse_args()
    work = ROOT / "tmp"
    work.mkdir(exist_ok=True)
    lab = Path(mkdtemp(dir=work, prefix="extract-cli-"))
    print(lab, flush=True)
    run(args.cli.absolute(), lab)
