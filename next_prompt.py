#!/usr/bin/python3 -I
import os
import shutil
import sys

if __name__ == "__main__":
    root = os.path.dirname(os.path.realpath(__file__))
    candidates = [
        os.environ.get("NEXT_PROMPT_BIN", ""),
        os.path.join(root, "bin", "next-prompt"),
        shutil.which("next-prompt") or "",
        "/opt/homebrew/bin/next-prompt",
        "/usr/local/bin/next-prompt",
        os.path.expanduser("~/.local/bin/next-prompt"),
        os.path.expanduser("~/go/bin/next-prompt"),
    ]
    self_path = os.path.realpath(__file__)
    binary = ""
    for p in candidates:
        if not (p and os.path.isfile(p) and os.access(p, os.X_OK)):
            continue
        try:
            if os.path.samefile(p, self_path):
                continue
        except OSError:
            continue
        binary = p
        break
    if not binary:
        sys.stderr.write(
            f'next-prompt: binary not found; install next-prompt or run "go build -o bin/next-prompt ./cmd/next-prompt" in {root}\n'
        )
        sys.exit(127)
    os.execv(binary, [binary, *sys.argv[1:]])
else:
    raise ImportError("next_prompt.py is a CLI shim forwarding to next-prompt; the legacy Python module has been removed")
