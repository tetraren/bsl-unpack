"""Stream the editable assets shared by Saby and Designer's hierarchical XML tree."""
from codecs import BOM_UTF8
from dataclasses import dataclass
from pathlib import PurePosixPath
from shutil import copyfileobj


PNG = b"\x89PNG\r\n\x1a\n"
OBJECT_MODULES = {"obj": "ObjectModule.bsl", "mgr": "ManagerModule.bsl"}
OBJECT_DIRS = {"Document": "Documents", "Catalog": "Catalogs",
               "InformationRegister": "InformationRegisters", "AccumulationRegister": "AccumulationRegisters"}


@dataclass(frozen=True)
class Asset:
    source: PurePosixPath
    destination: PurePosixPath
    is_module: bool

    def write_project_bytes(self, incoming, outgoing):
        if self.is_module:
            outgoing.write(BOM_UTF8)
        else:
            _expect(incoming, PNG)
            outgoing.write(PNG)
        copyfileobj(incoming, outgoing, 256 * 1024)

    def write_saby_bytes(self, incoming, outgoing):
        if self.is_module:
            # Designer emits a BOM. Editors can save UTF-8 without one.
            prefix = incoming.read(len(BOM_UTF8))
            if prefix != BOM_UTF8:
                outgoing.write(prefix)
        else:
            _expect(incoming, PNG)
            outgoing.write(PNG)
        copyfileobj(incoming, outgoing, 256 * 1024)


def _expect(stream, signature):
    if stream.read(len(signature)) != signature:
        raise ValueError("Ожидается ресурс в формате PNG")


def identify(relative, open_source):
    """Return a mapping only for an understood layout. Other assets stay with the metadata codec."""
    parts = relative.parts
    if len(parts) != 3:
        return None
    kind, name, file = parts
    if kind in OBJECT_DIRS:
        for code, filename in OBJECT_MODULES.items():
            if file == f"{kind}.{code}.bsl":
                return Asset(relative, PurePosixPath(OBJECT_DIRS[kind], name, "Ext", filename), True)
    if kind == "CommonPicture" and file == "CommonPicture.bin":
        with open_source() as stream:
            if stream.read(len(PNG)) == PNG:
                return Asset(relative, PurePosixPath("CommonPictures", name, "Ext", "Picture", "Picture.png"), False)
    return None
