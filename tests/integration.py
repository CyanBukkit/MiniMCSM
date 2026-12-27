#!/usr/bin/env python3
"""在 Linux/WSL2 上验证发布二进制与安装脚本，所有进程和数据使用临时目录。"""

import hashlib
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import time
import zipfile


ROOT = Path(__file__).resolve().parents[1]
BIN = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else ROOT / "dist/minimcsm-linux-amd64"


def test_cli():
    with tempfile.TemporaryDirectory(prefix="minimcsm-cli-") as temp:
        work = Path(temp)
        runtime = work / "runtime"
        runtime.mkdir()
        env = dict(os.environ, XDG_CONFIG_HOME=str(work / "config"), XDG_RUNTIME_DIR=str(runtime))

        def cli(*args, ok=True):
            result = subprocess.run([str(BIN), *args], env=env, text=True, capture_output=True, timeout=20)
            assert (result.returncode == 0) == ok, (args, result.returncode, result.stdout, result.stderr)
            return result

        order = ["BC", "login", "lobby", "survival", "bedwars"]
        cli("plan", "save", "--name", "network", "--names", "BC,bedwars,lobby,login,survival", "--json")
        # 第二次保存重新排序；后续每条 CLI 都是独立进程，验证持久化读取。
        cli("plan", "save", "--name", "network", "--names", ",".join(order), "--interval", "1")
        plan = json.loads(cli("plan", "show", "--name", "network", "--json").stdout)["plan"]
        assert plan["names"] == order and plan["interval"] == 1, plan
        plans = json.loads(cli("plan", "list", "--json").stdout)["plans"]
        assert plans == [plan], plans
        for args in [
            ("start", "--name", "BC", "--plan", "network"),
            ("start", "--names", "BC", "--plan", "network"),
            ("start", "--plan", "missing"),
            ("start", "--plan", "network", "--interval", "-1"),
            ("plan", "save", "--name", "../bad", "--names", "BC"),
            ("plan", "save", "--name", "network", "--names", "BC,BC"),
        ]:
            cli(*args, ok=False)
        assert not (runtime / "minimcsm.sock").exists(), "invalid input must not start daemon"

        log = (work / "daemon.log").open("w")
        daemon = subprocess.Popen([str(BIN), "daemon"], env=env, stdout=log, stderr=log)
        created = []
        try:
            deadline = time.monotonic() + 10
            while not (runtime / "minimcsm.sock").exists():
                assert daemon.poll() is None, (work / "daemon.log").read_text()
                assert time.monotonic() < deadline, "daemon socket timeout"
                time.sleep(0.05)
            ping = json.loads(cli("ping", "--json").stdout)
            assert ping["version"] == "1.3.3", ping
            events = work / "events"
            for name in order + ["single"]:
                command = f"printf '%s\\n' {name} >> {shlex.quote(str(events))}; exec sleep 60"
                cli("create", "--name", name, "--dir", str(work), "--command", command)
                created.append(name)
            start = time.monotonic()
            response = json.loads(cli("start", "--plan", "network", "--json").stdout)
            assert response["ok"] and [x["name"] for x in response["results"]] == order, response
            assert time.monotonic() - start >= 3.8, "saved interval was ignored"
            deadline = time.monotonic() + 3
            while not events.exists() or len(events.read_text().splitlines()) < len(order):
                assert time.monotonic() < deadline, "children did not write markers"
                time.sleep(0.02)
            assert events.read_text().splitlines() == order, events.read_text()
            for name in order:
                state = json.loads(cli("status", "--name", name, "--json").stdout)["instance"]
                assert state["running"], state
                cli("stop", "--name", name, "--force")
            # 单实例启动不受影响。
            cli("start", "--name", "single")
            cli("stop", "--name", "single", "--force")
            # 临时间隔覆盖、缺失实例失败后继续；失败退出码及逐项 JSON 必须保留。
            cli("plan", "save", "--name", "partial", "--names", "missing,BC,login", "--interval", "90")
            start = time.monotonic()
            result = json.loads(cli("start", "--plan", "partial", "--interval", "0", "--json", ok=False).stdout)
            assert time.monotonic() - start < 5, "interval override was ignored"
            assert [x["ok"] for x in result["results"]] == [False, True, True], result
            assert not result["ok"], result
            assert json.loads(cli("plan", "show", "--name", "partial", "--json").stdout)["plan"]["interval"] == 90
            cli("stop", "--names", "BC,login", "--interval", "0", "--force")
            # 原有 --names 顺序仍工作。
            response = json.loads(cli("start", "--names", "login,BC", "--interval", "0", "--json").stdout)
            assert [x["name"] for x in response["results"]] == ["login", "BC"], response
            cli("plan", "remove", "--name", "network")
            cli("plan", "show", "--name", "network", ok=False)
            cli("status", "--name", "BC")  # 删除编排不会删除实例。
            print("PASS CLI: persistence, reorder, actual child order, saved/override intervals, partial failure, single and legacy batch commands")
        finally:
            if daemon.poll() is None:
                for name in created:
                    subprocess.run([str(BIN), "stop", "--name", name, "--force"], env=env, capture_output=True, timeout=10)
                daemon.terminate()
                try:
                    daemon.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    daemon.wait()
            log.close()


def test_installer():
    with tempfile.TemporaryDirectory(prefix="minimcsm-install-") as temp:
        work = Path(temp)
        tools = work / "tools"
        tools.mkdir()
        stub = b'#!/bin/sh\ncase "$1" in version) echo "minimcsm 1.3.3";; *) exit 1;; esac\n'
        manifest = {"version": "1.3.3", "binaries": {"linux-amd64": {
            "file": "minimcsm-linux-amd64", "sha256": hashlib.sha256(stub).hexdigest()}}}
        (work / "version.json").write_text(json.dumps(manifest))
        (work / "binary").write_bytes(stub)
        with zipfile.ZipFile(work / "archive.zip", "w") as archive:
            archive.writestr("MiniMCSM-test/dist/version.json", json.dumps(manifest))
            archive.writestr("MiniMCSM-test/dist/minimcsm-linux-amd64", stub)
        curl = tools / "curl"
        curl.write_text('''#!/usr/bin/python3
import os, pathlib, shutil, sys
url = sys.argv[2]
dest = sys.argv[sys.argv.index("-o") + 1]
root = pathlib.Path(os.environ["FIXTURES"])
with open(os.environ["URL_LOG"], "a") as log:
    log.write(url + "\\n")
if url.endswith("version.json"):
    if os.environ["MODE"] == "fallback": sys.exit(22)
    source = "version.json"
elif url.endswith(".zip") or "/zipball/" in url:
    source = "archive.zip"
else:
    source = "binary"
shutil.copyfile(root / source, dest)
if os.environ["MODE"] == "corrupt" and source == "binary":
    pathlib.Path(dest).write_bytes(b"corrupt")
''')
        curl.chmod(0o755)
        pgrep = tools / "pgrep"
        pgrep.write_text("#!/bin/sh\nexit 1\n")
        pgrep.chmod(0o755)
        for source, ref, version in [("gitee", "", ""), ("github", "", ""), ("github", "v1.3.3", ""), ("github", "", "1.3.3")]:
            for mode in ["raw", "fallback", "corrupt"]:
                case = work / f"{source}-{ref}-{version}-{mode}"
                case.mkdir()
                url_log = case / "urls"
                env = dict(os.environ, HOME=str(case), PATH=str(tools) + ":" + os.environ["PATH"],
                           MINIMCSM_BIN_DIR=str(case / "bin"), MINIMCSM_SOURCE=source,
                           MINIMCSM_REF=ref, MINIMCSM_VERSION=version, FIXTURES=str(work), URL_LOG=str(url_log), MODE=mode)
                env.pop("RAW_BASE", None)
                result = subprocess.run(["bash", str(ROOT / "install.sh"), "--no-service"], env=env, capture_output=True, text=True, timeout=15)
                assert result.returncode == 0, (source, ref, mode, result.stdout, result.stderr)
                assert (case / "bin/minimcsm").read_bytes() == stub
                urls = url_log.read_text().splitlines()
                expected_ref = ref or ("v" + version if version else ("main" if source == "github" else "master"))
                raw_base = (f"https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/{expected_ref}" if source == "github"
                            else f"https://gitee.com/cyanbukkit/MiniMCSM/raw/{expected_ref}")
                assert urls[0] == raw_base + "/dist/version.json", urls
                if mode != "raw":
                    expected = (f"https://api.github.com/repos/CyanBukkit/MiniMCSM/zipball/{expected_ref}" if source == "github"
                                else f"https://gitee.com/cyanbukkit/MiniMCSM/repository/archive/{expected_ref}.zip")
                    assert urls[-1] == expected, urls
        # 默认来源继续是 Gitee；不允许将未知来源静默当成 Gitee。
        env = dict(os.environ, MINIMCSM_SOURCE="invalid")
        result = subprocess.run(["bash", str(ROOT / "install.sh"), "--no-service"], env=env, capture_output=True, text=True)
        assert result.returncode != 0 and "invalid" in result.stderr
        print("PASS installer: Gitee/GitHub raw, archive fallback, checksum rejection/fallback, branches and version tags (mock downloads)")


if __name__ == "__main__":
    test_cli()
    test_installer()
