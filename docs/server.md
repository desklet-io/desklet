# Running the host on a server

The host can run on an always-on Linux server, so tasks run while your own computer is off. The image
`ghcr.io/desklet-io/desklet` (amd64 and arm64) holds `desklet`, git, the GitHub CLI, Node.js with npm, bubblewrap and
`tini`. It starts `desklet host run` as the user `desklet` (uid 1000), and keeps the connection, the keys, the
settings and the sign-ins of git and `gh` in its home folder, `/home/desklet`, on a volume. Everything in
[host.md](host.md) applies; this page covers only what differs in a container. The quickest start is
`docker-compose.yml` ([Run in Docker](../README.md#run-in-docker)); below is the same with `docker run`.

## Add your programs

The image has no agent programs. Build your own image on top of it with the ones you use (`X.Y.Z` is a release
version without the `v`, or `latest`):

```dockerfile
FROM ghcr.io/desklet-io/desklet:X.Y.Z
USER root
RUN npm install -g @anthropic-ai/claude-code @openai/codex @google/gemini-cli
USER desklet
```

```bash
docker build -t my-desklet .
```

To update a program or the host, pull the new image, build again and start a new container on the same volume. With
`docker-compose.yml`, that is `docker compose build --pull --no-cache && docker compose up -d`.

## Connect

The one line that sets up your own computer isn't for a container: `desklet setup` also starts the host at login, and a
container has no login service. The image starts the host itself, so here you use the separate commands. Once the
container runs, `docker exec -it desklet desklet setup claude-code` finishes a program's sign-in there, and
`--full-access` allows [full access](host.md#full-access).

Connect and store a model key from short-lived containers on the volume. The connect command prints a code, which you
type in Desklet on any computer. Give the server a name, since a container's own host name is random:

```bash
docker volume create desklet
docker run -it --rm -v desklet:/home/desklet my-desklet host connect --no-browser --name=server
docker run -it --rm -v desklet:/home/desklet my-desklet host login claude-code --key
```

For pull requests, sign `gh` in the same way and choose HTTPS, so `gh` also signs git's pushes in:

```bash
docker run -it --rm -v desklet:/home/desklet --entrypoint gh my-desklet auth login
```

## Keep protection on

Agents run in bubblewrap inside the container, as on any Linux computer ([Protection](host.md#protection)). Docker's
defaults stop bubblewrap, so the host container needs two options:

- `--security-opt seccomp=unconfined`: Docker's system call filter refuses the user namespaces bubblewrap makes. This
  option turns that filter off for this container; bubblewrap still closes each agent's network, files and processes.
- `--security-opt systempaths=unconfined`: Docker covers parts of `/proc`, and bubblewrap can't mount the agent's own
  `/proc` over them.

On a server with AppArmor (Ubuntu, Debian), Docker's own profile also refuses the mounts and Ubuntu 24.04 refuses the
user namespaces. Load a profile that allows them, and add `--security-opt apparmor=desklet-host` to the `docker run`
below, or `- apparmor=desklet-host` under `security_opt` in `docker-compose.yml`:

```bash
printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile desklet-host flags=(unconfined) {\n  userns,\n}\n' \
  | sudo tee /etc/apparmor.d/desklet-host
sudo apparmor_parser -r /etc/apparmor.d/desklet-host
```

Start the host with the folders you want agents to work in. The host refuses a mount point itself, so mount a parent
folder and add the projects inside it. Files the agents write belong to uid 1000:

```bash
docker run -d --name desklet --restart unless-stopped \
  --security-opt seccomp=unconfined --security-opt systempaths=unconfined \
  -v desklet:/home/desklet -v /srv/projects:/work my-desklet
docker exec desklet desklet host doctor
docker exec desklet desklet host folder add /work/app
```

`desklet host doctor` must show protection on. Run one container per volume: a second host on the same connection
takes it over and the first stops working.

## Without protection

When the server allows no user namespaces, the host takes no tasks until you run
`docker exec -it desklet desklet host allow-unprotected`. Unprotected agents then take tasks only from you, never from
a person you shared a desk with ([Windows](host.md#windows) has the same rule). They can read and change everything the
container's user can: the host's connection, the model keys, the sign-ins of git and `gh` and every mounted folder.
The container still keeps them away from the rest of the server, as long as you mount nothing else.

## Without Docker

On a Linux server you log in to over ssh, use [the separate commands](host.md#the-separate-commands) too, with
`desklet host connect --no-browser`. They let you check each step and set what a server needs: after
`desklet host install`, run `loginctl enable-linger $USER`, or the host stops when you log out. `desklet setup` doesn't
do that.

## Checking the image

The image is signed with cosign and carries GitHub build provenance, like the release files
([Container image](verifying.md#container-image)).
