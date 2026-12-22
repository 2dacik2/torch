"""Prepares an update: release.py program version notes folder."""
import hashlib, json, pathlib, shutil, sys
program, version, notes, out = sys.argv[1:]
out = pathlib.Path(out)
out.mkdir(parents=True, exist_ok=True)
shutil.copyfile(program, out / "Torch.exe")
sha = hashlib.sha256((out / "Torch.exe").read_bytes()).hexdigest()
(out / "latest.json").write_text(json.dumps({"version": version, "sha256": sha, "notes": notes}, ensure_ascii=False), "utf-8")
