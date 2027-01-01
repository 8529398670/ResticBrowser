# Companion tools

Tools for the server this app runs on. They run beside the app, not in it, and the app works without them. They need Linux, Python 3, and restic for the jobs.

- `drive-bays/bay`: mounts, shares and unmounts the drives of a 4-bay USB enclosure by bay number.
- `drive-bays/bay-mac`: the same from a Mac, over SSH. `EliteDeskMountBay N` is short for `bay mount N`.
- `jobs/run.py`: runs a list of restic commands one after another. It can be stopped and started again at any time.
- `drive-bays/server.py` and `jobs/server.py`: small view-only pages on ports 8044 and 8045. The app's **Drives** and **Restic jobs** screens show the same, with a login.
- `system/`: the systemd units, the udev rule that names the bays, and a USB setting for the enclosure.

## Settings

Copy `local.example.json` to `local.json`, which git ignores:

- `bridges`: the serial number of the USB bridge of each bay. `cat /sys/bus/usb/devices/*/serial` lists them.
- `allowed`: the networks that may open the two pages, besides the server itself.

On a Mac, `~/.config/bay.conf` holds `BAY_HOST=` and `BAY_USER=` for `bay-mac`.

## Install

The units expect this folder at `~/ResticBrowser/companion`. Change the paths in them if it is somewhere else.

```
sudo ln -s ~/ResticBrowser/companion/drive-bays/bay /usr/local/bin/bay
sudo cp system/60-acasis-bays.rules /etc/udev/rules.d/    # then put the real serials in it
sudo cp system/acasis-no-uas.conf /etc/modprobe.d/
cp system/*.service ~/.config/systemd/user/
systemctl --user daemon-reload
```

`bay` runs `mount`, `umount`, `net usershare` and a few more with `sudo -n`, so your account needs sudo without a password for them.

## Jobs

A job is a file `jobs/defs/NAME.json`. `jobs/defs/example.json` shows one, and git ignores all others. Each step has:

- `id`, `title` and `cmd`. A `~` at the start of a word is your home folder.
- `needs`: drives that have to be mounted (`path`, `rw`, `device`) or another `job` that has to be done first. Until then the job waits and shows `say`.
- `ok`: the exit codes that count as done, and `warn`: what to say for one of them.
- `unlock`: a command to run first, to clear a lock that an interrupted run left behind.

```
mkdir -p jobs/state
systemctl --user restart job@NAME    # start or resume
systemctl --user stop job@NAME
```

Progress and logs are in `jobs/state/`. To show the jobs in the app, set `docker.restic_jobs_dir` to the `jobs` folder and run `docker/run.sh`.
