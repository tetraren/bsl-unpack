"""End-to-end test of the shipped executable, with an optional native 1C oracle."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
from tempfile import mkdtemp
import re


def run(cli, platform, lab, fixtures):
    db=lab/"sync.db"
    def command(*args,want=0):
        p=subprocess.run([cli,*map(str,args),"--db",str(db),"--json-progress"],capture_output=True,encoding="utf-8")
        if p.returncode!=want:
            raise AssertionError((args,p.returncode,p.stderr))
        if want==0:
            return json.loads(p.stdout.splitlines()[-1])
    def contents(path):
        return {p.relative_to(path):hashlib.sha256(p.read_bytes()).digest() for p in path.rglob("*") if p.is_file()}
    files=("TestBSL.cf","TestBSLext.cfe")
    for item in files:
        name=Path(item).stem
        tree=lab/name
        command("unpack",fixtures/item,tree)
        expected=contents(fixtures/name)
        assert contents(tree)==expected
        stats=command("unpack",fixtures/item,tree,"--use-cache")
        assert stats["cached"]==len(expected) and stats["created"]==stats["changed"]==0
    base=lab/"TestBSL"
    module=next(base.rglob("ObjectModule.bsl"))
    with module.open("ab") as stream:
        stream.write(b"\r\n// BSL Unpack CLI round-trip\r\n")
    png=next(base.rglob("*.png"))
    png.write_bytes(next((lab/"TestBSLext").rglob("*.png")).read_bytes())
    for item in files:
        command("pack",lab/Path(item).stem,lab/item)
    previous=(lab/files[0]).read_bytes()
    saved=lab/"withheld.png"
    png.rename(saved)
    try:
        command("pack",base,lab/files[0],"--force",want=3)
        assert (lab/files[0]).read_bytes()==previous
    finally:
        saved.rename(png)
    target=lab/"import"
    command("unpack",fixtures/files[0],target)
    modified=target/module.relative_to(base)
    original=modified.read_bytes()
    modified.write_bytes(original+b"// local")
    command("unpack",lab/files[0],target,"--use-cache",want=4)
    assert modified.read_bytes()==original+b"// local"
    modified.write_bytes(original)
    changed=command("unpack",lab/files[0],target,"--use-cache")
    assert changed["changed"]>=2 and modified.read_bytes()==module.read_bytes()
    if platform:
        env=dict(os.environ,TEMP=str(lab),TMP=str(lab),USERPROFILE=str(lab),APPDATA=str(lab/"profile"),LOCALAPPDATA=str(lab/"local"))
        def native(*args):
            with (lab/"ibcmd.log").open("ab") as log:
                subprocess.run([str(platform),*map(str,args),"--data="+str(lab/"server"),"--db-path="+str(lab/"infobase")],
                               cwd=lab,env=env,stdout=log,stderr=subprocess.STDOUT,check=True,timeout=180)
        native("infobase","create","--create-database")
        for item in files:
            name=Path(item).stem
            extension=["--extension="+name] if item.endswith(".cfe") else []
            native("config","load",*extension,lab/item)
            if extension:
                native("config","check",*extension)
            native("config","apply",*extension,"--force")
            result=lab/("native-"+name)
            result.mkdir()
            native("config","export",*extension,result)
            wanted=contents(lab/name)
            actual=contents(result)
            dump=Path("ConfigDumpInfo.xml")
            del actual[dump],wanted[dump]
            assert actual==wanted
            norm=lambda p: re.sub(rb'(?<= configVersion=")[^"]*',b"",p.read_bytes())
            assert norm(result/dump)==norm(lab/name/dump)
    print("Проверены CF/CFE, кэш, правки BSL и PNG, конфликт и отсутствие ресурса.",flush=True)


if __name__=="__main__":
    ap=argparse.ArgumentParser()
    ap.add_argument("--platform",type=Path)
    ap.add_argument("--cli",type=Path)
    args=ap.parse_args()
    root=Path(__file__).resolve().parents[2]
    lab=Path(mkdtemp(dir=root/".work",prefix="portable-cli-"))
    print(lab,flush=True)
    run(args.cli.resolve() if args.cli else root/"BSLunpack/dist/bslunpack.exe",args.platform,lab,root/"examples")
