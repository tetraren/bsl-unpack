"""Compare native XML and bslunpack XML after import by the installed EDT CLI."""
import argparse
from collections import Counter
import filecmp
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import xml.etree.ElementTree as ET

ROOT = Path(__file__).resolve().parents[2]
CASES = ("TestBSL.cf", "TestBSLext.cfe")


def xml_model(node):
    # Ignore indentation between elements. Preserve leaf values, attributes and order.
    text = node.text or ""
    if len(node) and not text.strip():
        text = ""
    children = [(xml_model(child), (child.tail or "") if (child.tail or "").strip() else "")
                for child in node]
    return node.tag, node.attrib, text, children


def compare_projects(reference, actual):
    def files(root):
        return {p.relative_to(root) for p in root.rglob("*") if p.is_file()}

    expected = files(reference)
    produced = files(actual)
    if expected != produced:
        raise ValueError(f"{actual.name}: missing {sorted(expected-produced)}, extra {sorted(produced-expected)}")
    for path in sorted(expected):
        a, b = reference / path, actual / path
        if filecmp.cmp(a, b, shallow=False):
            continue
        if path.name == ".project" or path.suffix in {".mdo", ".form", ".cai", ".cmi", ".rights"}:
            if xml_model(ET.parse(a).getroot()) == xml_model(ET.parse(b).getroot()):
                continue
        raise ValueError(f"{actual.name}: different content in {path}")
    types = Counter(p.suffix for p in expected if p.parts[0] == "src")
    needed = {".mdo", ".form", ".png"}
    if actual.name == "TestBSL":
        needed.add(".bsl")
    if (needed - types.keys() or Path("src/Configuration/Configuration.mdo") not in expected
            or Path("DT-INF/PROJECT.PMF") not in expected
            or ET.parse(actual / ".project").findtext("name") != actual.name):
        raise ValueError(f"{actual.name}: incomplete EDT project: {types}")
    return dict(sorted(types.items()))


def check_extension(group):
    ext = group / "TestBSLext"
    manifest = (ext / "DT-INF/PROJECT.PMF").read_text(encoding="utf-8").splitlines()
    if "Base-Project: TestBSL" not in manifest:
        raise ValueError(f"{ext}: missing base project reference")

    def identifiers(project, attribute):
        return {node.attrib[attribute] for file in (project / "src").rglob("*.mdo")
                for node in ET.parse(file).iter() if attribute in node.attrib}

    borrowed = identifiers(ext, "extendedConfigurationObject")
    missing = borrowed - identifiers(group / "TestBSL", "uuid")
    if not borrowed or missing:
        raise ValueError(f"{ext}: unresolved base object references: {missing}")
    if not (ext / "src/Documents/Поступление/Forms/ФормаДокумента/BaseForm/Form.form").is_file():
        raise ValueError(f"{ext}: missing borrowed base form")
    return len(borrowed)


def check(edt, cli, lab, scratch):
    temp = scratch / "tmp"
    profile = scratch / "profile"
    temp.mkdir()
    for path in (profile, profile / "roaming", profile / "local"):
        path.mkdir()
    env = dict(os.environ, TEMP=str(temp), TMP=str(temp), USERPROFILE=str(profile),
               APPDATA=str(profile / "roaming"), LOCALAPPDATA=str(profile / "local"))
    java_options = [f'"-Duser.home={profile.as_posix()}"', f'"-Djava.io.tmpdir={temp.as_posix()}"']
    env["JAVA_TOOL_OPTIONS"] = " ".join(filter(None, [env.get("JAVA_TOOL_OPTIONS"), *java_options]))
    fixtures = ROOT / "examples"
    for case in CASES:
        subprocess.run([cli, "unpack", fixtures / case, lab / "xml" / Path(case).stem,
                        "--db", lab / "sync.db"], cwd=lab, env=env, check=True)

    # Explicit project locations keep both pairs of projects alongside the report.
    result = {}
    for group, source in (("reference", fixtures), ("unpacked", lab / "xml")):
        workspace = scratch / group
        workspace.mkdir()
        (lab / group).mkdir()
        script = scratch / "import.1cedtcli"
        script.write_text(
            "import --configuration-files $1 --project $2\n"
            "import --configuration-files $3 --project $4 --base-project-name TestBSL\n",
            encoding="utf-8")
        args = [edt, "-data", workspace, "-timeout", "450", "-v", "-file", script]
        for case in CASES:
            name = Path(case).stem
            args.extend([source / name, lab / group / name])
        log = lab / f"{group}.log"
        print(f"EDT: {group}", flush=True)
        with log.open("wb") as output:
            proc = subprocess.run(args, cwd=scratch, env=env, stdout=output,
                                  stderr=subprocess.STDOUT, timeout=600)
        eclipse_log = workspace / ".metadata/.log"
        if eclipse_log.exists():
            shutil.copyfile(eclipse_log, lab / f"{group}-workspace.log")
        if proc.returncode:
            raise RuntimeError(f"EDT import failed ({proc.returncode}), see {log}")
        result[group + "_base_links"] = check_extension(lab / group)

    for case in CASES:
        name = Path(case).stem
        result[name] = compare_projects(lab / "reference" / name, lab / "unpacked" / name)
    (lab / "comparison.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(result, flush=True)


if __name__ == "__main__":
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--edt", type=Path, required=True)
    ap.add_argument("--cli", type=Path, default=ROOT / "BSLunpack/dist/bslunpack.exe")
    ap.add_argument("--workspace-parent", type=Path, default=ROOT / ".work",
                    help="Parent for a fresh temporary EDT workspace; its physical path must be free of #")
    args = ap.parse_args()
    parent = args.workspace_parent.resolve()
    if "#" in str(parent):
        ap.error("EDT 2026.2.2 truncates workspace paths containing #; supply --workspace-parent")
    work = ROOT / ".work"
    work.mkdir(exist_ok=True)
    lab = Path(tempfile.mkdtemp(dir=work, prefix="edt-import-"))
    scratch = Path(tempfile.mkdtemp(dir=parent, prefix="edt-check-"))
    print(f"Results: {lab}\nEDT workspace: {scratch}", flush=True)
    check(args.edt.resolve(strict=True), args.cli.resolve(strict=True), lab, scratch)
    if scratch.resolve().parent != parent or not scratch.name.startswith("edt-check-"):
        raise RuntimeError(f"Unexpected workspace path: {scratch}")
    shutil.rmtree(scratch)
