"""Offline XML/BSL conversion with Saby's brace codec and the pinned XML compiler."""
import argparse
import base64
from codecs import BOM_UTF8
import hashlib
import json
import os
import stat
import shutil
from pathlib import Path, PureWindowsPath
import re
import subprocess
import sys
from uuid import UUID
from xml.etree import ElementTree as ET
import zlib

from forms851 import decode, encode, normalize
from storage import last_member, MAX_FORM

MD = "{http://v8.1c.ru/8.3/MDClasses}"
LF = "{http://v8.1c.ru/8.3/xcf/logform}"
V8 = "{http://v8.1c.ru/8.1/data/core}"


def command(exe, *args):
    result=subprocess.run([str(exe),"cf",*map(str,args)],capture_output=True)
    try:
        report=json.loads(result.stdout or result.stderr)
    except ValueError as exc:
        raise ValueError("XML-кодек завершился без отчёта") from exc
    if result.returncode or not report.get("ok"):
        details=[e["message"] for e in report.get("export",{}).get("storage",{}).get("entries",[]) if e["disposition"]=="failed"]
        details.extend(e["message"] for e in report.get("errors",[]))
        raise ValueError("; ".join(details) or "Ошибка обработки CF/CFE")
    return report


def adapted(path, tmp):
    with path.open("rb") as source:
        member=last_member(source)
        blobs={n:b for n,(_,b) in member.entries.items()}
        ext="configinfo" in blobs
        if ext!=(path.suffix.lower()==".cfe"):
            raise ValueError("Расширение файла не соответствует типу конфигурации")
        if not ext and not {"root","versions","version"}<=blobs.keys():
            raise ValueError("Неполный CF")
        edits={}
        versions={}
        # The 8.5 extension manifest authenticates the original compressed rows.
        if ext:
            manifest=decode(blobs["configinfo"].plain(source,64<<20))
            items=manifest[-1]
            if len(items)!=1+int(items[0])*2:
                raise ValueError("Неполный configinfo")
            versions={k.strip('"').lower():base64.b64decode(v,validate=True) for k,v in zip(items[1::2],items[2::2])}
            if set(versions)!=set(blobs)-{"configinfo"} or len(versions)!=int(items[0]):
                raise ValueError("Не совпадает состав configinfo и CFE")
            for name,digest in versions.items():
                actual=hashlib.sha1()
                for chunk in blobs[name].chunks(source):
                    actual.update(chunk)
                if actual.digest()!=digest:
                    raise ValueError("Неверная контрольная сумма CFE: "+name)
        else:
            rows=decode(blobs["versions"].plain(source,64<<20))
            info=rows[0]
            if info[0]!="1" or len(info)!=2+int(info[1])*2:
                raise ValueError("Неподдерживаемый формат списка versions")
            kept=[]
            for name,version in zip(info[2::2],info[3::2]):
                key=name.strip('"').lower()
                if not key or key in blobs:
                    kept.extend([name,version])
                else:
                    UUID(key)  # A historical UUID without a stored object.
            if len(kept)!=len(info)-2:
                edits["versions"]=zlib.compress(encode([["1",str(len(kept)//2),*kept]]),wbits=-15)
        for name,blob in blobs.items():
            if not name.endswith(".0"):
                continue
            # Only decode brace-form bodies. PNG, module subcontainers and other assets stream untouched.
            chunks=blob.chunks(source)
            inflater=zlib.decompressobj(-15)
            prefix=b""
            for chunk in chunks:
                prefix+=inflater.decompress(chunk,12-len(prefix))
                if len(prefix)>=12 or inflater.eof:
                    break
            if not prefix.removeprefix(BOM_UTF8).startswith(b"{4,"):
                continue
            data=blob.plain(source,MAX_FORM)
            if not re.match(rb"(?:\xef\xbb\xbf)?\{4,\s*\{59,",data):
                continue
            fixed=normalize(data)
            if fixed is not None:
                edits[name]=zlib.compress(fixed,wbits=-15)
        if edits and ext:
            for i in range(1,len(items),2):
                key=items[i].strip('"').lower()
                if key in edits:
                    items[i+1]=base64.b64encode(hashlib.sha1(edits[key]).digest()).decode()
            edits["configinfo"]=zlib.compress(encode(manifest),wbits=-15)
        if edits:
            view=tmp/("reader"+path.suffix)
            with view.open("xb") as output:
                member.rewrite(source,output,edits)
            return view,versions
        return path,versions


def extension_inventory(tree, entries, versions):
    """Reconstruct the native CFE dump inventory from original CAS hashes and the exported objects."""
    root=ET.Element("ConfigDumpInfo",{"xmlns":"http://v8.1c.ru/8.3/xcf/dumpinfo","xmlns:xen":"http://v8.1c.ru/8.3/xcf/enums",
        "xmlns:xs":"http://www.w3.org/2001/XMLSchema","xmlns:xsi":"http://www.w3.org/2001/XMLSchema-instance","format":"Hierarchical","version":"2.21"})
    group=ET.SubElement(root,"ConfigVersions")
    names={}
    objects={}
    for row in entries:
        for name in row["outputs"]:
            p=tree/name
            if p.suffix.lower()!=".xml":
                continue
            doc=ET.parse(p).getroot()
            if doc.tag!=MD+"MetaDataObject":
                continue
            obj=doc[0]
            objects[p]=obj
    for path,obj in sorted(objects.items(),key=lambda x:len(x[0].parts)):
        key=obj.attrib["uuid"].lower()
        kind=obj.tag.removeprefix(MD)
        name=obj.findtext(MD+"Properties/"+MD+"Name")
        owners=[pp for pp in objects if path.is_relative_to(pp.with_suffix(""))]
        owner=max(owners,key=lambda p:len(p.parts)) if owners else None
        label=(names[objects[owner].attrib["uuid"].lower()][0]+"." if owner else "")+kind+"."+name
        names[key]=(label,obj)
    for row in entries:
        key=row["logical_name"].lower()
        if key in names or key not in versions:
            continue
        parent=key.split(".")[0]
        outputs=[Path(p) for p in row["outputs"]]
        if parent not in names or not outputs:
            raise ValueError("Неизвестная запись расширения: "+key)
        external=min(outputs,key=lambda p:len(p.parts)).stem
        names[key]=(names[parent][0]+"."+external,None)
    def children(dst,obj,label):
        for child in obj.findall(MD+"ChildObjects/*"):
            if "uuid" in child.attrib:
                rel=label+"."+child.tag.removeprefix(MD)+"."+child.findtext(MD+"Properties/"+MD+"Name")
                sub=ET.SubElement(dst,"Metadata",name=rel,id=child.attrib["uuid"])
                children(sub,child,rel)
    for key,(label,obj) in sorted(names.items(),key=lambda kv:kv[1][0]):
        node=ET.SubElement(group,"Metadata",name=label,id=key,configVersion=versions[key].hex())
        if obj is not None:
            children(node,obj,label)
    ET.indent(root,space="\t")
    body=ET.tostring(root,encoding="unicode").replace(" />","/>")
    (tree/"ConfigDumpInfo.xml").write_bytes(BOM_UTF8+('<?xml version="1.0" encoding="UTF-8"?>\n'+body).replace("\n","\r\n").encode())


def unpack(exe, path, tree, tmp, only=(), progress=None):
    if progress:
        progress("xml_prepare")
    view,versions=adapted(path,tmp)
    selection = [arg for relative in only for arg in ("--only-file", relative)]
    if progress:
        progress("xml_write")
    report=command(exe,"export",view,tree,"--platform","8.5.1",*selection)
    if progress:
        progress("xml_finalize")
    entries=report["export"]["storage"]["entries"]
    for row in entries:
        if row["disposition"]!="supported" and row["logical_name"] not in {"root","version","versions"}:
            raise ValueError("Неподдерживаемая запись конфигурации: "+row["logical_name"])
        for p in row["outputs"]:
            rel=Path(p)
            if rel.parts[0]!="Documents" or rel.name!="Form.xml":
                continue
            dest=tree/rel
            body=dest.read_bytes()
            doc=ET.fromstring(body)
            main=next((a for a in doc.findall(LF+"Attributes/"+LF+"Attribute") if a.findtext(LF+"MainAttribute")=="true"),None)
            if main is None or not (main.findtext(LF+"Type/"+V8+"Type") or "").startswith("cfg:DocumentObject."):
                continue
            # The native XML writer emits the document object's implicit posting defaults.
            fields=("AutoTime","UsePostingMode","RepostOnWrite")
            if all(doc.find(LF+f) is None for f in fields):
                at=body.find(b"\r\n\t<AutoCommandBar ")
                if at<0:
                    raise ValueError("Неподдерживаемое расположение командной панели "+p)
                values=("CurrentOrLast","Auto","true")
                defaults="".join(f"\r\n\t<{f}>{v}</{f}>" for f,v in zip(fields,values))
                dest.write_bytes(body[:at]+defaults.encode()+body[at:])
    if versions and not only:
        extension_inventory(tree,entries,versions)


def extract(exe, container, target, tmp, paths):
    selected = {}
    for path in paths:
        normalized = path.replace("\\", "/")
        relative = PureWindowsPath(normalized)
        if (relative.anchor or relative.is_reserved() or relative.as_posix() != normalized
                or any(part in {"", ".", ".."} or part.endswith((".", " "))
                       or any(c in part for c in '<>:"|?*') or PureWindowsPath(part).is_reserved()
                       for part in normalized.split("/"))):
            raise ValueError(f"Недопустимый относительный путь: {path}")
        key = normalized.casefold()
        if key == "configdumpinfo.xml":
            raise ValueError("ConfigDumpInfo.xml создаётся при полной распаковке.")
        if key in selected:
            raise ValueError(f"Повторяющийся путь: {path}")
        selected[key] = normalized
    unpack(exe, container, tmp / "selected", tmp, selected.values())
    target.mkdir()
    for path in selected.values():
        src = tmp / "selected" / path
        if not src.is_file():
            raise ValueError(f"Выгрузка не создала файл: {path}")
        dest = target / path
        dest.parent.mkdir(parents=True, exist_ok=True)
        src.rename(dest)


def check_tree(source, result):
    # The compiler must preserve all source bytes that carry project content.
    inventory=source/"ConfigDumpInfo.xml"
    if inventory.exists():
        def records(file):
            return {node.get("id"):node.get("name") for node in ET.parse(file).iter() if node.tag.endswith("}Metadata") and node.get("id")}
        compiled=records(result/"ConfigDumpInfo.xml")
        for key,label in records(inventory).items():
            parent,sep,_=key.partition(".")
            if sep and parent in compiled and key not in compiled:
                raise ValueError("При сборке пропал ресурс объекта из ConfigDumpInfo.xml: "+label)
    def files(tree):
        return {p.relative_to(tree) for p in tree.rglob("*") if p.is_file() and p!=tree/"ConfigDumpInfo.xml"}
    old,new=files(source),files(result)
    if old!=new:
        raise ValueError("Состав после сборки различается: "+", ".join(map(str,sorted(old^new)[:8])))
    for name in sorted(old):
        with (source/name).open("rb") as a,(result/name).open("rb") as b:
            if hashlib.file_digest(a,"sha256").digest()==hashlib.file_digest(b,"sha256").digest():
                continue
        if name.suffix.lower()==".xml" and ET.canonicalize(from_file=source/name,strip_text=False)==ET.canonicalize(from_file=result/name,strip_text=False):
            continue
        raise ValueError("Обратная проверка выявила изменение "+str(name))


def pack(exe, source, output, tmp, database=None):
    # A filtered snapshot keeps Git, SQLite and recovered files out of the compiler.
    view=tmp/"input"
    view.mkdir()
    for directory,dirs,files in os.walk(source,onerror=lambda error: (_ for _ in ()).throw(error)):
        parent=Path(directory)
        for name in dirs.copy()+files:
            path=parent/name
            if (parent==source and name.casefold() in {".git",".deleted","bsl-sync-data"}) or name.casefold().startswith(".bslunpack-tmp-") or (database and any(path==Path(str(database)+suffix) for suffix in ("","-wal","-shm","-journal"))):
                if name in dirs:
                    dirs.remove(name)
                continue
            info=path.lstat()
            if info.st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT:
                raise ValueError("Ссылка в проекте: "+str(path))
            dest=view/path.relative_to(source)
            if name in dirs:
                dest.mkdir()
            else:
                try:
                    os.link(path,dest)
                except OSError:
                    shutil.copyfile(path,dest)
    source=view
    cfg=ET.parse(source/"Configuration.xml").getroot().find(MD+"Configuration")
    if cfg is None or (cfg.find(MD+"Properties/"+MD+"ConfigurationExtensionPurpose") is not None)!=(output.suffix.lower()==".cfe"):
        raise ValueError("Тип проекта не соответствует запрошенному CF/CFE")
    command(exe,"bootstrap",source,output,"--base-free","--platform","8.5.1","--revision","format15")
    command(exe,"verify",output)
    unpack(exe,output,tmp/"check",tmp)
    check_tree(source,tmp/"check")


if __name__=="__main__":
    ap=argparse.ArgumentParser()
    ap.add_argument("operation",choices=["unpack","pack","extract"])
    ap.add_argument("source",type=Path)
    ap.add_argument("target",type=Path)
    ap.add_argument("tmp",type=Path)
    ap.add_argument("engine",type=Path)
    ap.add_argument("--db",type=Path)
    ap.add_argument("--file", action="append", default=[])
    ap.add_argument("--json-progress", action="store_true")
    args=ap.parse_args()
    try:
        if args.operation=="unpack":
            def progress(stage):
                print(json.dumps({"event": "progress", "stage": stage}), flush=True)
            unpack(args.engine,args.source,args.target,args.tmp,progress=progress if args.json_progress else None)
        elif args.operation=="extract":
            if not args.file:
                raise ValueError("Укажите пути к файлам для выборочной распаковки.")
            extract(args.engine, args.source, args.target, args.tmp, args.file)
        else:
            pack(args.engine,args.source,args.target,args.tmp,args.db)
    except Exception as error:
        print(error,file=sys.stderr)
        sys.exit(3)
