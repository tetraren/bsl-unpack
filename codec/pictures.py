"""Designer XML 2.21 for ordinary single-PNG CommonPicture objects."""
from codecs import BOM_UTF8
from copy import deepcopy
import re
from uuid import UUID
from xml.etree import ElementTree as ET


V8 = "http://v8.1c.ru/"
NAMESPACES = {
    "": "8.3/MDClasses", "app": "8.2/managed-application/core",
    "cfg": "8.1/data/enterprise/current-config", "cmi": "8.2/managed-application/cmi",
    "ent": "8.1/data/enterprise", "lf": "8.2/managed-application/logform",
    "pal": "8.1/data/ui/colors/palette", "style": "8.1/data/ui/style",
    "sys": "8.1/data/ui/fonts/system", "v8": "8.1/data/core", "v8ui": "8.1/data/ui",
    "web": "8.1/data/ui/colors/web", "win": "8.1/data/ui/colors/windows",
    "xen": "8.3/xcf/enums", "xpr": "8.3/xcf/predef", "xr": "8.3/xcf/readable",
}
READABLE = {"": "8.3/xcf/extrnprops", "xr": NAMESPACES["xr"]}
MD = "{" + V8 + NAMESPACES[""] + "}"
EX = "{" + V8 + READABLE[""] + "}"
XR = "{" + V8 + READABLE["xr"] + "}"
BOOL = {"0": "false", "1": "true"}


def document(tag, namespaces):
    attrs = {"xmlns" + (":" + prefix if prefix else ""): V8 + url for prefix, url in namespaces.items()}
    attrs.update({"xmlns:xs": "http://www.w3.org/2001/XMLSchema",
                  "xmlns:xsi": "http://www.w3.org/2001/XMLSchema-instance", "version": "2.21"})
    return ET.Element(tag, attrs)


def serialize(root):
    ET.indent(root, space="\t")
    body = ET.tostring(root, encoding="unicode")
    body = re.sub(r"(<[\w:.-]+) />", r"\1/>", body)
    return BOM_UTF8 + ('<?xml version="1.0" encoding="UTF-8"?>\n' + body).replace("\n", "\r\n").encode("utf-8")


def render(meta, uuid):
    obj = meta["header"][0][1]
    params = meta["info"][0][1]
    if (meta.get("obj_version") not in {"805", "80501"} or len(obj) != 4
            or len(obj[1]) != 9 or obj[1][5] != "0" or params[1:] != ["0", "-1", "-1"]):
        raise ValueError("Неподдерживаемый вариант общей картинки")
    root = document("MetaDataObject", NAMESPACES)
    props = ET.SubElement(ET.SubElement(root, "CommonPicture", uuid=str(UUID(uuid))), "Properties")
    ET.SubElement(props, "Name").text = meta["name"]
    synonym = ET.SubElement(props, "Synonym")
    for lang, text in meta["name2"].items():
        item = ET.SubElement(synonym, "v8:item")
        ET.SubElement(item, "v8:lang").text = lang
        ET.SubElement(item, "v8:content").text = text
    ET.SubElement(props, "Comment").text = meta["comment"]
    ET.SubElement(props, "AvailabilityForChoice").text = BOOL[obj[2]]
    ET.SubElement(props, "AvailabilityForAppearance").text = BOOL[obj[3]]
    desc = document("ExtPicture", READABLE)
    picture = ET.SubElement(desc, "Picture")
    ET.SubElement(picture, "xr:Abs").text = "Picture.png"
    ET.SubElement(picture, "xr:LoadTransparent").text = BOOL[params[0]]
    return serialize(root), serialize(desc)


def structure(element):
    content = element.text
    if len(element) and content and not content.strip():
        content = None
    tail = element.tail if element.tail and element.tail.strip() else None
    return (element.tag, tuple(sorted(element.attrib.items())), content, tail, tuple(structure(child) for child in element))


def apply_flags(meta, uuid, description, picture):
    """Apply supported edits, rejecting changes to properties this adapter cannot yet encode."""
    updated = deepcopy(meta)
    md_root, res_root = ET.fromstring(description), ET.fromstring(picture)
    props = md_root.find(f"{MD}CommonPicture/{MD}Properties")
    if props is None:
        raise ValueError("Отсутствуют свойства CommonPicture")
    raw_bool = {"false": "0", "true": "1"}
    header = updated["header"][0][1]
    header[2] = raw_bool[props.findtext(MD + "AvailabilityForChoice")]
    header[3] = raw_bool[props.findtext(MD + "AvailabilityForAppearance")]
    updated["info"][0][1][0] = raw_bool[res_root.findtext(f"{EX}Picture/{XR}LoadTransparent")]
    for supplied, regenerated in zip((md_root, res_root), render(updated, uuid)):
        if structure(supplied) != structure(ET.fromstring(regenerated)):
            raise ValueError("Обнаружена неподдерживаемая правка описания CommonPicture")
    return updated
