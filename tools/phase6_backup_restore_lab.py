"""Run Phase 6 backup.restore acceptance in a disposable network-none container."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import uuid


ROOT = Path(__file__).resolve().parents[1]


def main():
    evidence = Path(tempfile.mkdtemp(prefix="phase6-restore-", dir=os.environ.get("TMPDIR")))
    dockerfile = evidence / "Dockerfile"
    dockerfile.write_text(
        """FROM restic/restic@sha256:c907f4b76cf63e41517573a37b0319ff78b83db524aac3401a1cf54521d8f2a4 AS restic
FROM golang:1.27.4-bookworm
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mariadb-server mariadb-client && rm -rf /var/lib/apt/lists/*
COPY --from=restic /usr/bin/restic /usr/bin/restic
WORKDIR /src
COPY . .
RUN go test -c ./internal/verbs -o /phase6-restore-lab.test
"""
    )
    tag = "novapanel-phase6-restore:" + uuid.uuid4().hex[:12]
    name = "novapanel-phase6-restore-" + uuid.uuid4().hex[:12]
    commands = evidence / "commands.log"

    def run(*args, check=True):
        result = subprocess.run(args, cwd=ROOT, capture_output=True, timeout=600)
        with commands.open("ab") as log:
            log.write(("$ " + " ".join(args) + "\n").encode())
            log.write(result.stdout + result.stderr)
            log.write(f"\nexit={result.returncode}\n".encode())
        if check and result.returncode:
            raise RuntimeError(f"command failed; evidence={evidence}: {args}")
        return result

    try:
        sha = run("git", "rev-parse", "HEAD").stdout.decode().strip()
        (evidence / "source-sha.txt").write_text(sha + "\n")
        run("docker", "build", "-f", str(dockerfile), "-t", tag, ".")
        command = (
            "set -eu; mkdir -p /run/mysqld; "
            "printf '%s\\n' disposable-network-none >/run/novapanel-phase6-fixture; "
            "mariadb-install-db --no-defaults --datadir=/var/lib/mysql --auth-root-authentication-method=normal --skip-test-db >/tmp/install.log; "
            "mariadbd --no-defaults --user=root --datadir=/var/lib/mysql --socket=/run/mysqld/mysqld.sock --pid-file=/run/mysqld/mysqld.pid --log-error=/tmp/mariadb.log --skip-networking --innodb-buffer-pool-size=64M --innodb-log-file-size=16M & "
            "i=0; until mariadb --no-defaults --protocol=socket --user=root -e 'SELECT 1' >/dev/null 2>&1; do i=$((i+1)); test $i -lt 100 || { cat /tmp/mariadb.log; exit 1; }; sleep .1; done; "
            "mariadb --no-defaults --protocol=socket --user=root -e \"DELETE FROM mysql.global_priv WHERE User='root' AND Host<>'localhost'; DELETE FROM mysql.global_priv WHERE User=''; FLUSH PRIVILEGES;\"; "
            "NOVAPANEL_PHASE6_RESTORE_LAB=1 NOVAPANEL_MARIADB_DISPOSABLE=network-none /phase6-restore-lab.test -test.run '^TestBackupRestoreDisposableLab$' -test.v"
        )
        run(
            "docker", "create", "--name", name, "--network", "none", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges:true", "--memory", "1g", "--memory-swap", "1g",
            "--cpus", "2", "--pids-limit", "256", "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m",
            "--tmpfs", "/run:rw,nosuid,nodev,size=32m", "--tmpfs", "/var/lib/mysql:rw,nosuid,nodev,size=512m",
            "--entrypoint", "/bin/sh", tag, "-c", command,
        )
        inspect = json.loads(run("docker", "inspect", name).stdout)[0]
        host = inspect["HostConfig"]
        assert host["NetworkMode"] == "none" and not host["PortBindings"]
        assert host["CapDrop"] == ["ALL"] and not host["Privileged"]
        assert "no-new-privileges:true" in host["SecurityOpt"]
        (evidence / "container.json").write_text(json.dumps(inspect, indent=2) + "\n")
        result = run("docker", "start", "-a", name)
        if b"--- PASS: TestBackupRestoreDisposableLab" not in result.stdout:
            raise RuntimeError(f"acceptance marker missing; evidence={evidence}")
        (evidence / "result.txt").write_text("PASS typed confirm, pre-restore safety snapshot, malformed restore preserves live sentinel, successful scratch swap.\n")
        print("PASS", evidence)
    finally:
        run("docker", "rm", "-f", name, check=False)
        run("docker", "image", "rm", tag, check=False)


if __name__ == "__main__":
    main()
