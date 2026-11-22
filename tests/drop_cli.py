"""Exercise Explorer's single-path invocation from an unrelated working directory."""
import json
from pathlib import Path
import shutil
import subprocess
from tempfile import mkdtemp

ROOT = Path(__file__).resolve().parents[2]


def run(exe, lab):
    cwd = lab / "другая рабочая папка"
    cwd.mkdir()
    database = lab / "data" / "sync.db"

    def invoke(source, *flags, answer="", expected=0, db=database):
        result = subprocess.run([exe, source, *flags, "--db", db, "--json-progress"],
                                cwd=cwd, input=answer, capture_output=True,
                                encoding="utf-8", timeout=90)
        assert result.returncode == expected, (result.returncode, result.stderr)
        assert "SyntaxWarning: invalid escape sequence" not in result.stderr, result.stderr
        events = [json.loads(line) for line in result.stdout.splitlines()]
        return (events[-1] if events else {}), result.stderr

    for fixture in ("TestBSL.cf", "TestBSLext.cfe"):
        # A folder's name can contain spaces and dots. Its metadata selects the format.
        binary = lab / ("Мой проект." + Path(fixture).stem + Path(fixture).suffix.upper())
        shutil.copyfile(ROOT / "examples" / fixture, binary)
        project = binary.with_suffix("")
        result, log = invoke(binary, "--use-cache")
        assert result["created"] in (19, 11) and (project / "Configuration.xml").is_file()
        absent_db = lab / "discard" / "sync.db"
        for path, question in ((binary, "Репозиторий существует, обновить? y/n"),
                               (project, "Файл существует, перезаписать? y/n")):
            before = binary.read_bytes()
            stamp = binary.stat().st_mtime_ns
            result, log = invoke(path, answer="n\n", db=absent_db)
            assert result["event"] == "cancelled" and question in log
            assert not absent_db.exists() and binary.stat().st_mtime_ns == stamp and binary.read_bytes() == before
        result, log = invoke(binary, "--use-cache", answer="Y\n")
        assert result["cached"] == result["skipped"] and "обновить?" in log
        result, log = invoke(binary, "--use-cache", "--force")
        assert result["cached"] and "y/n" not in log
        binary.unlink()
        result, log = invoke(project)
        assert result["event"] == "result" and binary.is_file() and "y/n" not in log
        result, log = invoke(project, answer="y\n")
        assert result["event"] == "result" and "перезаписать?" in log
        result, log = invoke(project, "--force")
        assert result["event"] == "result" and "y/n" not in log
        invoke(project, "--use-cache", expected=2)
    assert not list(cwd.iterdir())
    print("Пройдены проверки одного пути, CF/CFE, y/n, --force, --use-cache и выбора родительской папки.")


if __name__ == "__main__":
    run(ROOT / "BSLunpack/dist/bslunpack.exe", Path(mkdtemp(dir=ROOT/".work", prefix="drop-cli-")))
