#!/usr/bin/env python3
"""Deploy the green develop head to one local Rootless Docker stand."""

import argparse
import base64
from contextlib import nullcontext
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode
from urllib.request import Request, urlopen

REPOSITORY = "MinistrBob/kilo-man"
REMOTE = f"https://github.com/{REPOSITORY}.git"
REF = "refs/heads/develop"
PROJECT = "kilo-man"
SERVICES = ("coordinator", "web", "entry")
IMAGE_KEYS = {
    "coordinator": "KILO_MAN_COORDINATOR_IMAGE",
    "executor": "KILO_MAN_EXECUTOR_IMAGE",
}
SHA = re.compile(r"[0-9a-f]{40}")

# Run as the same mapped UID/GID as the coordinator. Only this directory is mounted.
SQLITE_HELPER = """
import shutil, sqlite3, sys, tempfile
from pathlib import Path

mode = sys.argv[1]
database = 'file:/data/km/km.sqlite'
with sqlite3.connect(database + ('?mode=rw' if mode == 'restore' else '?mode=ro'),
                     uri=True, timeout=10) as db:
    if mode == 'idle':
        print(int(not db.execute("SELECT 1 FROM calls WHERE finished_at='' LIMIT 1").fetchone()))
    elif mode == 'schema':
        print(db.execute('SELECT version FROM schema_migrations ORDER BY version').fetchall())
    else:
        with tempfile.TemporaryDirectory() as folder:
            snapshot = Path(folder) / 'km.sqlite'
            if mode == 'restore':
                with snapshot.open('wb') as output:
                    shutil.copyfileobj(sys.stdin.buffer, output)
                with sqlite3.connect(snapshot) as source:
                    if source.execute('PRAGMA integrity_check').fetchall() != [('ok',)]:
                        raise RuntimeError('invalid snapshot')
                    source.backup(db)
            elif mode == 'backup':
                with sqlite3.connect(snapshot) as target:
                    db.backup(target)
                    if target.execute('PRAGMA integrity_check').fetchall() != [('ok',)]:
                        raise RuntimeError('invalid snapshot')
                with snapshot.open('rb') as source:
                    shutil.copyfileobj(source, sys.stdout.buffer)
"""


class DeployError(Exception):
    pass


def log(message):
    print(message, flush=True)


def run(args, label, *, capture=True, data=None, stdin=None, stdout=None, timeout=150):
    # Compose errors and process output can contain expanded environment values.
    try:
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("COMPOSE_", "KILO_MAN_"))
               and key not in ("DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_GID", "BUILDX_BUILDER",
                               "GIT_TRACE", "GIT_CURL_VERBOSE")}
        env["GIT_TERMINAL_PROMPT"] = "0"
        result = subprocess.run(
            args, check=True, input=data, stdin=stdin, timeout=timeout, env=env,
            stdout=stdout if stdout is not None else (subprocess.PIPE if capture else None),
            stderr=subprocess.DEVNULL if capture else None,
        )
    except (subprocess.SubprocessError, OSError) as error:
        raise DeployError(f"{label}: {type(error).__name__}") from None
    return result.stdout or b""


def write_atomic(path, content):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as output:
        temporary = Path(output.name)
        output.write(content)
        output.flush()
        os.fsync(output.fileno())
    try:
        temporary.replace(path)
    finally:
        temporary.unlink(missing_ok=True)


def develop_head():
    result = run(["git", "-c", "credential.helper=", "ls-remote", "--exit-code", REMOTE, REF],
                 "Проверка develop", timeout=30).decode().split()
    if len(result) != 2 or result[1] != REF or not SHA.fullmatch(result[0]):
        raise DeployError("GitHub не вернул SHA develop")
    return result[0]


def green_ci(revision):
    query = urlencode({"branch": "develop", "event": "push", "head_sha": revision,
                       "per_page": 100})
    request = Request(f"https://api.github.com/repos/{REPOSITORY}/actions/workflows/ci.yml/runs?{query}",
                      headers={"Accept": "application/vnd.github+json", "User-Agent": "kilo-man-stand"})
    try:
        with urlopen(request, timeout=20) as response:
            runs = json.load(response)["workflow_runs"]
    except (OSError, ValueError, KeyError):
        raise DeployError("Не удалось прочитать push-CI на GitHub") from None
    matches = [item for item in runs if item.get("head_sha") == revision
               and item.get("head_branch") == "develop" and item.get("event") == "push"]
    latest = max(matches, key=lambda item: (item["run_number"], item["run_attempt"]), default={})
    return latest.get("status") == "completed" and latest.get("conclusion") == "success"


def image_env(original, images):
    lines = original.splitlines(keepends=True)
    for target, key in IMAGE_KEYS.items():
        pattern = re.compile(rf"\s*{key}\s*=")
        indexes = [index for index, line in enumerate(lines) if pattern.match(line)]
        if len(indexes) != 1:
            raise DeployError(f"В .env требуется одна обычная строка {key}=…")
        lines[indexes[0]] = f"{key}={images[target]}\n"
    return "".join(lines)


class Stand:
    def __init__(self, directory, project, docker):
        self.directory = directory
        self.prefix = [*docker, "compose", "--project-name", project, "--project-directory",
                       str(directory), "--env-file", str(directory / ".env"),
                       "-f", str(directory / "compose.yml"),
                       "-f", str(directory / "compose.override.yml"), "--profile", "lead"]
        self.docker = docker
        # The executor is a template under the manual profile, not a service to start.
        config = self.compose("--profile", "manual", "config", "--no-env-resolution", "--format", "json")
        self.config = json.loads(config)["services"]

    def compose(self, *args):
        return run([*self.prefix, *args], "Docker Compose")

    def container(self, name):
        return self.compose("ps", "-q", name).decode().strip()

    def image(self, name, running=False):
        if running:
            container = self.container(name)
            if not container:
                raise DeployError(f"Сервис {name} не запущен")
            return run([*self.docker, "inspect", "--format", "{{.Image}}", container],
                       f"Образ запущенного {name}").decode().strip()
        return self.config[name]["image"]

    def database(self):
        mounts = self.config["coordinator"]["volumes"]
        mount = next((item for item in mounts if item["target"] == "/data/km"
                      and item["type"] == "bind"), None)
        if not mount:
            raise DeployError("Не найден bind mount /data/km")
        return mount["source"]

    def health(self, address, ca):
        entry = self.container("entry")
        if not entry:
            raise DeployError("Angie не запущен")
        config = self.config["entry"]
        host = config["environment"]["KILO_MAN_WEB_HOST"]
        user = config["environment"]["KILO_MAN_WEB_USER"]
        port = next(int(item["published"]) for item in config["ports"] if item["target"] == 443)
        password = run([*self.docker, "exec", entry, "cat", "/run/kilo-man/web.passwd"],
                       "Чтение учётных данных проверки").rstrip(b"\r\n")
        basic = base64.b64encode(user.encode() + b":" + password)
        endpoint = f"https://{host}:{port}/api/tree.json"
        ip = ipaddress.ip_address(address)
        resolved = f"[{ip}]" if ip.version == 6 else str(ip)
        response = run(["curl", "--fail", "--silent", "--noproxy", "*", "--max-time", "5",
                        "--cacert", ca, "--resolve", f"{host}:{port}:{resolved}",
                        "--config", "-", "--", endpoint], "Защищённая проверка API панели",
                       data=b'header = "Authorization: Basic ' + basic + b'"\n', timeout=10)
        tree = json.loads(response)
        if not isinstance(tree, dict) or not {"Projects", "Loose", "Project"} <= tree.keys():
            raise DeployError("Панель не вернула дерево проектов из SQLite")

    def check_socket(self, socket):
        for service in ("coordinator", "leader"):
            if not any(item.get("source") == socket and item["target"] == "/var/run/docker.sock"
                       and item["type"] == "bind" for item in self.config[service]["volumes"]):
                raise DeployError(f"{service}: Compose не монтирует пользовательский сокет")


def inspect_image(docker, image, field):
    return run([*docker, "image", "inspect", "--format", field, image],
               "Проверка локального образа").decode().strip()


def current_revision(stand):
    coordinator = stand.image("coordinator", running=True)
    if stand.image("web", running=True) != coordinator or not stand.container("entry"):
        raise DeployError("Текущие coordinator, web и entry не образуют работающий комплект")
    if stand.container("leader") and stand.image("leader", running=True) != coordinator:
        raise DeployError("Запущенный leader использует другой образ")
    for name in SERVICES:
        if inspect_image(stand.docker, stand.image(name), "{{.Id}}") != stand.image(name, running=True):
            raise DeployError(f"Текущий Compose указывает на другой образ {name}")
    command = json.loads(run([*stand.docker, "inspect", "--format", "{{json .Config.Cmd}}",
                              stand.container("coordinator")], "Параметры координатора"))
    if "--executor-image" not in command:
        raise DeployError("У текущего координатора отсутствует параметр --executor-image")
    executor = command[command.index("--executor-image") + 1]
    if executor != stand.image("executor"):
        raise DeployError("Текущий координатор использует другую ссылку на образ executor")
    revisions = {inspect_image(stand.docker, image, '{{index .Config.Labels "org.opencontainers.image.revision"}}')
                 for image in (coordinator, stand.image("executor"))}
    if len(revisions) != 1 or not SHA.fullmatch(next(iter(revisions))):
        raise DeployError("Текущая пара образов не имеет общего полного OCI SHA")
    return revisions.pop()


def local_image(docker, image):
    try:
        inspect_image(docker, image, "{{.Id}}")
    except DeployError:
        run([*docker, "pull", image], f"Получение базового образа {image}", capture=False, timeout=900)


def candidate_git(directory, current, revision):
    git = ["git", "-c", "credential.helper=", "--git-dir", str(directory)]
    if not (directory / "HEAD").is_file():
        run(["git", "init", "--bare", str(directory)], "Создание отдельного кеша Git")
    try:
        run([*git, "cat-file", "-e", f"{revision}^{{commit}}"], "Проверка кеша Git")
    except DeployError:
        run([*git, "fetch", "--no-tags", REMOTE, REF], "Получение исходников develop", timeout=300)
        if run([*git, "rev-parse", "FETCH_HEAD"], "Проверка полученного SHA").decode().strip() != revision:
            raise DeployError("develop изменился после проверки CI")
    run([*git, "merge-base", "--is-ancestor", current, revision],
        "Кандидат должен продолжать историю развёрнутого SHA")
    return git


def documentation_only(git, current, revision):
    # Treat a rename as removal plus addition so moving code into docs still deploys.
    paths = run([*git, "diff", "--name-only", "--no-renames", "-z", current, revision, "--"],
                "Сравнение кандидата с развёрнутым SHA").split(b"\0")[:-1]
    return all(path == b"README.md" or path.startswith(b"docs/") and path.endswith(b".md")
               for path in paths)


def prepare_release(state, git, revision, old, socket):
    release = state / "releases" / revision
    if not release.is_dir():
        with tempfile.TemporaryDirectory(dir=state) as temporary, tempfile.TemporaryFile(dir=state) as archive:
            run([*git, "archive", revision], "Снимок исходников", stdout=archive)
            archive.seek(0)
            run(["tar", "-xf", "-", "-C", temporary], "Распаковка исходников", stdin=archive)
            Path(temporary).rename(release)

    images = {name: f"kilo-man-{name}:{revision}" for name in IMAGE_KEYS}
    for name, tag in images.items():
        label = '{{index .Config.Labels "org.opencontainers.image.revision"}}'
        try:
            built = inspect_image(old.docker, tag, label) == revision
        except DeployError:
            built = False
        if not built:
            log(f"Сборка {name} для {revision}")
            run([*old.docker, "build", "--target", name, "--build-arg", f"REVISION={revision}",
                 "-t", tag, str(release)], f"Сборка {name}", capture=False, timeout=3600)
            if inspect_image(old.docker, tag, label) != revision:
                raise DeployError(f"Неверная метка OCI образа {name}")

    # Local files enter the release only after the build. Keep the live checkout untouched.
    write_atomic(release / ".env", image_env((old.directory / ".env").read_text(), images).encode())
    write_atomic(release / "compose.override.yml", (old.directory / "compose.override.yml").read_bytes())
    new = Stand(release, PROJECT, old.docker)
    new.check_socket(socket)
    if any(new.image(name) != tag for name, tag in images.items()):
        raise DeployError("Compose переопределяет собранную пару образов")
    if new.image("web") != images["coordinator"] or new.image("leader") != images["coordinator"]:
        raise DeployError("Панель или leader используют несовместимый образ")
    if new.database() != old.database() or new.config["coordinator"]["user"] != old.config["coordinator"]["user"]:
        raise DeployError("Изменилось монтирование или UID/GID базы. Требуется ручная выкладка")
    local_image(old.docker, new.image("entry"))
    return new


def database(stand, helper, mode, **io):
    return run([*stand.docker, "run", "--rm", "-i", "--pull", "never", "--network", "none",
                "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user",
                stand.config["coordinator"]["user"], "--mount", f"type=bind,src={stand.database()},dst=/data/km",
                "--entrypoint", "python3", helper, "-c", SQLITE_HELPER, mode],
               f"SQLite {mode}", **io)


def idle(stand, helper):
    containers = run([*stand.docker, "ps", "-q", "--filter", "label=kilo-man.call"],
                     "Проверка контейнеров вызовов")
    return not containers.strip() and database(stand, helper, "idle").strip() == b"1"


def wait_healthy(stand, revision, address, ca):
    for attempt in range(15):
        try:
            if current_revision(stand) != revision:
                raise DeployError("Запущен неожиданный SHA")
            stand.health(address, ca)
            return
        except (DeployError, ValueError, KeyError, StopIteration):
            if attempt < 14:
                time.sleep(2)
    raise DeployError(f"Версия {revision} не прошла проверку контейнеров и HTTPS")


def deploy(state, old, new, current, revision, helper, address, ca):
    pending = state / "pending.json"
    active = state / "active"
    leader = bool(old.container("leader"))
    snapshot = state / "backups" / f"{time.time_ns()}-{revision}.sqlite"
    write_atomic(pending, json.dumps({"old": str(old.directory), "new": str(new.directory),
                                      "backup": str(snapshot), "leader": leader}).encode())
    stopped = False
    started = False
    try:
        if leader:
            old.compose("stop", "leader")
        if not idle(old, helper):
            if leader:
                old.compose("start", "leader")
            pending.unlink()
            log("Появился вызов, выкладка отложена")
            return
        stopped = True
        old.compose("stop", *SERVICES)
        with tempfile.NamedTemporaryFile(dir=snapshot.parent) as output:
            database(old, helper, "backup", stdout=output)
            os.fsync(output.fileno())
            # Keep a verified snapshot, and let the context remove the temporary name.
            os.link(output.name, snapshot)
        schema = database(old, helper, "schema")
        started = True
        new.compose("up", "-d", "--pull", "never", "--no-build", "--force-recreate", "coordinator")
        new.compose("up", "-d", "--pull", "never", "--no-build", "--force-recreate", "web", "entry")
        wait_healthy(new, revision, address, ca)
    except (DeployError, ValueError, KeyError, OSError):
        log("Выкладка не удалась, восстанавливаю прежние сервисы")
        if started:
            new.compose("stop", *SERVICES)
            try:
                same_schema = database(old, helper, "schema") == schema
            except DeployError:
                same_schema = False
            if not same_schema:
                with snapshot.open("rb") as source:
                    database(old, helper, "restore", stdin=source)
        if stopped:
            old.compose("up", "-d", "--pull", "never", "--no-build", "--force-recreate", *SERVICES)
            wait_healthy(old, current, address, ca)
        if leader:
            old.compose("up", "-d", "--pull", "never", "--no-build", "leader")
        write_atomic(state / "failed-sha", revision.encode())
        pending.unlink()
        raise
    write_atomic(active, str(new.directory).encode())
    # After the leader starts it may create new work. Never roll back its DB automatically.
    if leader:
        new.compose("up", "-d", "--pull", "never", "--no-build", "--force-recreate", "leader")
        if not new.container("leader") or current_revision(new) != revision:
            raise DeployError("Новый leader не прошёл проверку, проверь pending.json")
    pending.unlink()
    (state / "failed-sha").unlink(missing_ok=True)
    log(f"Выложен {revision}, резервная копия SQLite: {snapshot}")


def run_deploy(state, args):
    if (state / "pending.json").exists():
        raise DeployError("Осталась незавершённая выкладка. Сначала проверь pending.json")
    active = state / "active"
    directory = Path(active.read_text().strip() if active.exists() else os.environ["KM_STAND_DIR"])
    context = os.environ.get("KM_DOCKER_CONTEXT", "rootless")
    docker = ["docker", "--context", context]
    endpoint = run(docker + ["context", "inspect", context, "--format", "{{.Endpoints.docker.Host}}"],
                   "Проверка сокета Docker").decode().strip()
    runtime = os.environ.get("XDG_RUNTIME_DIR", f"/run/user/{os.getuid()}")
    socket = f"{runtime}/docker.sock"
    if os.getuid() == 0 or endpoint != f"unix://{socket}":
        raise DeployError("Ожидается пользовательский сокет Rootless Docker")
    security = json.loads(run(docker + ["info", "--format", "{{json .SecurityOptions}}"],
                              "Проверка Rootless Docker"))
    if "name=rootless" not in security:
        raise DeployError("Docker-контекст не указывает на Rootless Docker")
    old = Stand(directory, PROJECT, docker)
    old.check_socket(socket)
    current = current_revision(old)
    if args.check:
        old.health(os.environ["KM_HTTPS_ADDRESS"], os.environ["KM_HTTPS_CA"])
    revision = develop_head()
    if current == revision:
        log(f"Стенд уже на {revision}")
        return
    checked_docs = state / "checked-docs"
    comparison = f"{current} {revision}\n"
    if checked_docs.exists() and checked_docs.read_text() == comparison:
        log(f"У {revision} только изменения документации, стенд остаётся на {current}")
        return
    failed = state / "failed-sha"
    if failed.exists() and failed.read_text() == revision and not args.retry:
        log(f"Выкладка {revision} уже откатывалась, повтор только вручную с --retry")
        return
    if not green_ci(revision):
        log(f"Ожидаю успешный push-CI для {revision}")
        return
    # A dry run may read the active configuration, but must not update the deploy cache.
    git_directory = tempfile.TemporaryDirectory() if args.check else nullcontext(state / "git")
    with git_directory as directory:
        git = candidate_git(Path(directory), current, revision)
        docs_only = documentation_only(git, current, revision)
    if docs_only:
        if not args.check:
            write_atomic(checked_docs, comparison.encode())
        log(f"У {revision} только изменения документации, стенд остаётся на {current}")
        return
    log(f"Стенд: {current}. develop прошёл push-CI: {revision}")
    if args.check:
        return

    ca = os.environ["KM_HTTPS_CA"]
    address = os.environ["KM_HTTPS_ADDRESS"]
    old.health(address, ca)
    new = prepare_release(state, git, revision, old, socket)
    helper = os.environ.get("KM_SQLITE_IMAGE", "python:3.13-slim")
    local_image(docker, helper)
    if develop_head() != revision:
        log("develop изменился во время сборки, выкладка отложена")
        return
    if not green_ci(revision):
        log("push-CI перестал подтверждать кандидат, выкладка отложена")
        return
    if not idle(old, helper):
        log("Есть незавершённые вызовы, выкладка отложена")
        return
    deploy(state, old, new, current, revision, helper, address, ca)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="только проверить стенд и push-CI")
    parser.add_argument("--retry", action="store_true", help="разрешить повтор после отката этого SHA")
    args = parser.parse_args()
    os.umask(0o077)
    state = Path(os.environ.get("KM_STATE_DIR", Path.home() / ".local/state/kilo-man-autodeploy")).resolve()
    try:
        if args.check:
            run_deploy(state, args)
            return 0
        state.mkdir(parents=True, exist_ok=True)
        if state.stat().st_uid != os.getuid() or stat.S_IMODE(state.stat().st_mode) & 0o077:
            raise DeployError("Каталог состояния должен принадлежать учётке запуска и иметь права 700")
        with (state / "lock").open("a") as lock:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                log("Другой запуск автодеплоя уже работает")
                return 0
            for name in ("releases", "backups"):
                (state / name).mkdir(exist_ok=True)
            run_deploy(state, args)
    except DeployError as error:
        log(f"Ошибка: {error}")
        return 1
    except (OSError, ValueError, KeyError, TypeError, IndexError, StopIteration) as error:
        log(f"Ошибка локальной конфигурации или данных: {type(error).__name__}")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
