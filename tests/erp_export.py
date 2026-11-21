"""Run the ERP CF single-path regression against a fresh portable build."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
from tempfile import mkdtemp
import time
from xml.etree import ElementTree as ET

ROOT = Path(__file__).absolute().parents[2]
ERP = "Enterprise20_2_6_2_76_cf.cf"
FORM = Path("DataProcessors/РаботаСРезультатамиОбмена/Forms/ОбъектыКПоискуИУстановкеСоответствий/Ext/Form.xml")
LF = "{http://v8.1c.ru/8.3/xcf/logform}"
V8UI = "{http://v8.1c.ru/8.1/data/ui}"
DUMP = "{http://v8.1c.ru/8.3/xcf/dumpinfo}"
SHARED_ID = "101a1a01-0001-4001-a001-000000000002"


def verify_form_properties(tree):
    form = "Forms/ФормаЭлемента/Ext/Form.xml"
    tooltip = tree / "Catalogs/ДокументыРеализацииПолномочийНалоговыхОрганов" / form
    border = ET.parse(tooltip).find(f".//{LF}ExtendedTooltip[@id='55']/{LF}Border")
    assert border is not None and border.get("width") == "1", tooltip
    assert border.findtext(V8UI + "style") == "Double", tooltip

    for catalog, table in (("НефинансовыеПоказателиБюджетов", 599),
                           ("ПоказателиБюджетов", 313), ("СтатьиБюджетов", 222)):
        path = tree / "Catalogs" / catalog / form
        assert ET.parse(path).findtext(f".//{LF}Table[@id='{table}']/{LF}HierarchyPanelLocation") == "None", path

    for path in (
        "DataProcessors/ТестированиеОперацийЗакрытийМесяца/Forms/Форма/Ext/Form.xml",
        "Documents/ИсследованиеКачестваТоваров/Forms/РезультатыИсследованияКачества/Ext/Form.xml",
    ):
        commands = ET.parse(tree / path).iter(LF + "ExcludedCommand")
        assert sum(command.text == "DeselectAll" for command in commands) == 1, path

    settings = "DataProcessors/ФормированиеПеремещенийПоЗаказамНаПроизводство/Forms/Форма/Ext/Form.xml"
    table = ET.parse(tree / settings).find(f".//{LF}Table[@id='834']")
    assert table is not None and table.findtext(LF + "ComplexSettingsViewMode") == "Show", settings


def verify(tree):
    verify_form_properties(tree)
    label = ET.parse(tree / FORM).find(f".//{LF}LabelField[@id='95']")
    assert label is not None, FORM
    assert label.findtext(LF + "TitleBackColor") == "style:ЦветФонаШапкиТаблицыБежевый"
    elements = [child.tag.removeprefix(LF) for child in label]
    assert elements.index("Title") < elements.index("TitleBackColor") < elements.index("EditMode")

    inventory = ET.parse(tree / "ConfigDumpInfo.xml").getroot()
    owners = set()
    for owner in inventory.findall(f"{DUMP}ConfigVersions/{DUMP}Metadata"):
        for child in owner.findall(f"{DUMP}Metadata[@id='{SHARED_ID}']"):
            assert child.attrib["name"] == owner.attrib["name"] + ".Attribute.Партнер"
            owners.add(owner.attrib["name"])
    assert owners == {"AccumulationRegister.ДенежныеСредства" + suffix for suffix in (
        "Безналичные", "ВКассахККМ", "ВПути", "Наличные")}, owners


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cli", type=Path, default=ROOT / "BSLunpack/dist/bslunpack.exe")
    parser.add_argument("--cf", type=Path, default=ROOT / "examples" / ERP)
    args = parser.parse_args()
    work = ROOT / "tmp"
    work.mkdir(exist_ok=True)
    lab = Path(mkdtemp(dir=work, prefix="erp-cli-"))
    print(lab, flush=True)
    binary = lab / ERP
    try:
        os.link(args.cf, binary)
    except OSError:
        shutil.copyfile(args.cf, binary)
    start = time.monotonic()
    with (lab / "unpack.log").open("wb") as stdout, (lab / "errors.log").open("wb") as stderr:
        subprocess.run([args.cli.absolute(), binary.name, "--db", lab / "sync.db", "--json-progress"],
                       cwd=lab, stdout=stdout, stderr=stderr, check=True, timeout=1800)
    verify(binary.with_suffix(""))
    stats = json.loads((lab / "unpack.log").read_bytes().splitlines()[-1])
    assert stats["event"] == "result" and stats["created"] > 0, stats
    print(f"{stats['created']} files exported in {time.monotonic() - start:.1f} s", flush=True)
