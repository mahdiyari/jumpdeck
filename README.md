# jumpdeck

SSH but in a browser tab. I got tired of typing `ssh`. I didn't like the other options. I wanted something intuitive, bug-free, performant, and non-slop. I'll maintain this actively since I use it daily. The only goal of this app is to satisfy my needs which is accessing and monitoring my servers from all of my devices including my phone.

More features will probably be introduced but the overall vibe is going to be K.I.S.S. since I hate overly complicated stuff.

Showcase video: https://www.youtube.com/watch?v=JiTfXGysRq8

![six panes: terminals, files and graphs from four servers](docs/tiling.png)

![overview of six servers with cpu, memory, disk and load](docs/overview.png)

It does wallpapers. The most important feature.

![the same overview over an anime wallpaper](docs/wallpaper.webp)

![appearance settings: wallpaper, opacity, blur and terminal themes](docs/settings.webp)

![add host form](docs/add-host.webp)

## What it does

- Feature rich terminals that keep running when you close the tab or lose the connection
- Start on your laptop, continue on your phone. Same terminal
- Tiling, with workspaces that follow you to every browser
- File manager. Edit files in place, copy between servers, open as root
- Live stats, 30 days of graphs, and alerts while it's open
- Tunnels
- Command history and snippets
- Jump hosts, and import from your `~/.ssh/config`
- Encrypted backups, two-factor login, one-click updates

## Install

Make a directory and put this in a `compose.yaml`:

```yaml
services:
  jumpdeck:
    image: ghcr.io/mahdiyari/jumpdeck
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - jumpdeck-data:/data

volumes:
  jumpdeck-data:
```

```sh
docker compose up -d
docker compose logs   # has your setup code
```

Server on the public internet? setup [https](MANUAL.md#https) before you set a password. And ufw won't save you, docker ignores it.

Go to `http://your-server:8080` and set a password. Done :)

Or you can just start the docker container without compose:

```sh
docker run -d --name jumpdeck --restart unless-stopped \
  -p 8080:8080 -v jumpdeck-data:/data ghcr.io/mahdiyari/jumpdeck
docker logs jumpdeck
```

## Updates

Updates are done manually by clicking update on the web panel.

## Docs

[Sure](MANUAL.md).

## Is it safe

Safe as it gets (though nothing is truly "safe"). Secrets are encrypted. At home, plain http should be fine. Anywhere else, use [https](MANUAL.md#https). More about [security](SECURITY.md).

## Don't

forget the password. There's no password reset. Tradeoff of being secure.

## Priorities

1. No bugs. No "slop". Thoroughly tested and reviewed code.
2. Performance
3. Simple and intuitive

## Maybe later

Other users. VNC/RDP. Windows version. AI (a way for your agents to interact with jumpdeck).

## Made with

- go. the server.
- svelte and typescript. web panel.
- rust. half a megabyte that keeps your shells alive
- sqlite. so there's no database to set up

xterm.js does the terminals and codemirror does the editor.

## AI

Of course I used AI. And will continue to do so. "Engineering" and testing is from me and coding from my lovely agent.

## License

[Apache 2.0](LICENSE)

