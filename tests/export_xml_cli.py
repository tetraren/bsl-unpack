"""Verify the SQLite-free XML export used to prepare EDT imports."""
import json
import os
from pathlib import Path
import shutil
import subprocess
from tempfile import mkdtemp

ROOT = Path(__file__).resolve().parents[2]
STAGES = ("export-xml", "xml_prepare", "xml_write", "xml_finalize", "xml_check", "xml_publish")


def run(exe, lab):
    env = dict(os.environ, TEMP=str(lab), TMP=str(lab), TMPDIR=str(lab))
    bundle = lab / "bin"
    bundle.mkdir()
    shutil.copyfile(exe, bundle / exe.name)
    shutil.copytree(exe.parent / "codec", bundle / "codec")
    exe = bundle / exe.name
    for name in ("TestBSL.cf", "TestBSLext.cfe"):
        source = ROOT / "examples" / name
        native = source.with_suffix("")
        dest = lab / source.stem
        cmd = [exe, "export-xml", source, dest, "--json-progress"]
        result = subprocess.run(cmd, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                encoding="utf-8", cwd=lab, env=env, timeout=90)
        events = [json.loads(line) for line in result.stdout.splitlines()]
        assert tuple(e["stage"] for e in events[:-1]) == STAGES, events
        paths = {p.relative_to(dest) for p in dest.rglob("*") if p.is_file()}
        assert paths == {p.relative_to(native) for p in native.rglob("*") if p.is_file()}
        assert events[-1]["event"] == "result" and events[-1]["files"] == len(paths)
        for path in paths:
            assert (dest / path).read_bytes() == (native / path).read_bytes(), path
        assert subprocess.run(cmd, capture_output=True, cwd=lab, env=env, timeout=90).returncode == 2
    bad = lab / "invalid.cf"
    bad.write_bytes(b"bad")
    dest = lab / "invalid"
    failed = subprocess.run([exe, "export-xml", bad, dest], capture_output=True,
                            cwd=lab, env=env, timeout=90)
    assert failed.returncode == 3 and failed.stderr
    assert {p.name for p in lab.iterdir()} == {"TestBSL", "TestBSLext", bad.name, "bin"}
    assert {p.name for p in bundle.iterdir()} == {exe.name, "codec"}
    print("Direct export: native CF and CFE match byte for byte, destination guard and invalid input passed.")


if __name__ == "__main__":
    run(ROOT / "BSLunpack/dist/bslunpack.exe", Path(mkdtemp(dir=ROOT / ".work", prefix="export-xml-")))
