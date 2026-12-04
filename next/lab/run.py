#!/usr/bin/env python3
"""Run the committed Starter Panel on an explicitly authorized disposable engine."""

import argparse
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import tempfile
import uuid
from urllib.parse import urlsplit


ROOT = Path(__file__).resolve().parents[2]
LABEL = "io.novapanel.next.lab"


def sanitized_endpoint(endpoint):
    url = urlsplit(endpoint)
    if url.query or url.fragment or "\n" in endpoint or "\r" in endpoint:
        raise ValueError("unsupported Docker endpoint")
    if url.scheme in ("unix", "npipe") and not url.netloc and url.path.startswith("/"):
        return url.scheme + "://" + url.path
    if url.scheme in ("ssh", "tcp", "http", "https") and url.hostname and not url.path.strip("/"):
        if url.password is not None or (url.username is not None and url.scheme != "ssh"):
            raise ValueError("credential-bearing Docker endpoint refused")
        host = url.hostname
        if ":" in host:
            host = f"[{host}]"
        return f"{url.scheme}://{host}" + (f":{url.port}" if url.port is not None else "")
    raise ValueError("unsupported Docker endpoint")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--context", required=True, help="named disposable Docker context; default is refused")
    parser.add_argument("--authorize-endpoint", required=True, help="sanitized endpoint of the authorized disposable engine")
    parser.add_argument("--commit", required=True, help="full 40-character SHA containing the lab artifacts")
    args = parser.parse_args()
    if args.context == "default" or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", args.context):
        parser.error("choose a named non-default Docker context")
    if not re.fullmatch(r"[0-9a-f]{40}", args.commit):
        parser.error("use a full lowercase commit SHA")

    env = {key: value for key, value in os.environ.items() if not key.upper().startswith("DOCKER_") or key.upper() == "DOCKER_CONFIG"}
    docker = ("docker", "--context", args.context)
    context = subprocess.run((*docker, "context", "inspect", args.context), cwd=ROOT, env=env, capture_output=True, timeout=20)
    if context.returncode:
        parser.error("Docker context inspection failed; no engine commands were run")
    endpoint = json.loads(context.stdout)[0]["Endpoints"]["docker"]["Host"]
    try:
        safe_endpoint = sanitized_endpoint(endpoint)
    except ValueError as err:
        parser.error(str(err))
    if args.authorize_endpoint != safe_endpoint:
        parser.error(f"authorization did not match named context {args.context} at {safe_endpoint}; no engine commands were run")

    evidence = Path(tempfile.mkdtemp(prefix="novapanel-next-lab-"))
    (evidence / "source-sha.txt").write_text(args.commit + "\n", encoding="utf-8")
    (evidence / "engine.json").write_text(json.dumps({"context": args.context, "endpoint": safe_endpoint}, indent=2) + "\n", encoding="utf-8")
    print(f"Evidence: {evidence}", flush=True)
    name = "novapanel-next-lab-" + uuid.uuid4().hex
    image = name + ":local"

    def run(*command, check=True, stdin=None, timeout=90):
        with (evidence / "commands.log").open("ab") as log:
            log.write(("$ " + shlex.join(command) + "\n").encode())
            log.flush()
            result = subprocess.run(command, cwd=ROOT, env=env, stdin=stdin, capture_output=True, timeout=timeout)
            output = result.stdout + result.stderr
            if endpoint != safe_endpoint:
                output = output.replace(endpoint.encode(), safe_endpoint.encode())
            log.write(output + f"\nexit={result.returncode}\n".encode())
        if check and result.returncode:
            raise RuntimeError(f"{command[0]} command failed; see {evidence / 'commands.log'}")
        return result

    def engine(*command, **kwargs):
        return run(*docker, *command, **kwargs)

    def owned(kind, resource, template):
        result = engine(kind, "inspect", "--format", template, resource, check=False)
        return result.returncode == 0 and result.stdout.decode().strip() == name

    volume_label = '{{index .Labels "' + LABEL + '"}}'
    config_label = '{{index .Config.Labels "' + LABEL + '"}}'
    run("git", "cat-file", "-e", args.commit + ":next/lab/Dockerfile")
    engine("version", "--format", "{{.Server.Version}}")
    created = []
    try:
        with tempfile.TemporaryFile() as archive:
            subprocess.run(("git", "archive", "--format=tar", args.commit, "next"), cwd=ROOT, stdout=archive, check=True, timeout=90)
            with (evidence / "commands.log").open("a", encoding="utf-8") as log:
                log.write(f"$ git archive --format=tar {args.commit} next | docker --context {args.context} build … -\n")
            archive.seek(0)
            engine("build", "--network=default", "-f", "next/lab/Dockerfile", "--label", f"{LABEL}={name}",
                   "--label", f"org.opencontainers.image.revision={args.commit}", "-t", image, "-", stdin=archive, timeout=1800)
        created.append(("image", image, config_label))
        engine("volume", "create", "--label", f"{LABEL}={name}", name)
        created.append(("volume", name, volume_label))
        if not owned("volume", name, volume_label):
            raise RuntimeError("volume ownership check failed")
        engine("create", "--name", name, "--label", f"{LABEL}={name}", "--init", "--network", "none",
               "--security-opt", "no-new-privileges:true", "--memory", "768m", "--memory-swap", "768m", "--cpus", "2",
               "--pids-limit", "256", "--mount", f"type=volume,src={name},dst=/var/lib/novapanel", image)
        created.append(("container", name, config_label))
        if not owned("container", name, config_label):
            raise RuntimeError("container ownership check failed")
        details = json.loads(engine("container", "inspect", "--format", "{{json .HostConfig}}", name).stdout)
        if (details["Privileged"] or details["NetworkMode"] != "none" or details["PortBindings"] or details["Binds"]
                or len(details["Mounts"]) != 1 or details["Mounts"][0]["Source"] != name
                or details["Mounts"][0]["Target"] != "/var/lib/novapanel" or details["Mounts"][0]["Type"] != "volume"):
            raise RuntimeError("container isolation check failed")
        engine("start", name)
        engine("exec", name, "python3", "/lab/scenario.py", "exercise", timeout=600)
        engine("restart", "--time", "120", name, timeout=170)
        engine("exec", name, "python3", "/lab/scenario.py", "after-restart", timeout=120)
    finally:
        failures = []
        for kind, resource, template in (("container", name, config_label), ("volume", name, volume_label), ("image", image, config_label)):
            try:
                if not owned(kind, resource, template):
                    if (kind, resource, template) in created:
                        failures.append(f"{kind} {resource} (ownership could not be verified)")
                    continue
                options = ()
                if kind == "container":
                    engine("logs", resource, check=False)
                    options = ("-f",)
                if engine(kind, "rm", *options, resource, check=False).returncode:
                    failures.append(f"{kind} {resource}")
            except (OSError, subprocess.TimeoutExpired):
                failures.append(f"{kind} {resource} (Docker unavailable)")
        if failures:
            raise RuntimeError("could not remove owned resources: " + ", ".join(failures))
    (evidence / "result.txt").write_text("PASS: committed snapshot, HTTP acceptance, restart and owned-resource cleanup.\n", encoding="utf-8")


if __name__ == "__main__":
    main()
