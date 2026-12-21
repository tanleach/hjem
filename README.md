# Hjem

Hjem is a private household event log for people, vehicles, appliances, and
anything else you want to track. Log an oil change against a car, repeat a
routine from a person's timeline, or record a power outage without linking it
to an item.

## Run with Docker Compose

```sh
docker compose up --build -d
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). The SQLite database
lives in the Compose `data` volume, which persists across container restarts
and ordinary `docker compose down`. Set these in a local `.env` as needed:

```dotenv
HJEM_PORT=8080
HJEM_BIND=127.0.0.1
HJEM_TZ=America/New_York
```

`HJEM_TZ` defaults to `UTC`. Hjem stores event times as UTC instants and uses
the configured time zone for entry, display, and date filters.

The **Children** tab is enabled by default. For deployments that don't need it,
set `HJEM_CHILDREN_TAB=false` in `.env` and run `docker compose up -d`.
This hides the tab and disables its care page. Existing items and events stay
on their regular timelines.

### Private access

Hjem is single-user and has no built-in login. Compose defaults to the Docker
host's loopback interface. For direct access from a trusted LAN, set `HJEM_BIND`
to the Docker host's LAN IP, run `docker compose up -d`, and open that IP with
`HJEM_PORT` from the other device. Anyone who can reach the port can use the log.

Alternatively, keep the loopback binding and forward the port from a device
with SSH access:

```sh
ssh -N -L 127.0.0.1:8080:127.0.0.1:8080 user@docker-host
```

Then open `http://127.0.0.1:8080` on that device. For phone access without an SSH
tunnel, put Hjem behind a private, access-controlled route such as an authenticated
HTTPS proxy or a private VPN proxy. Keep unauthenticated access off shared
networks and the public internet.

## Using the log

1. Use **Add item** to add a car, person, or other item. Use **View all** in the
   sidebar to browse tracked items.
2. Open its timeline and choose **Log event**. Enter an event type and, if
   useful, a past time, title, reading, or notes. A blank time means now.
3. On the item's timeline, tap a **Quick log** button to repeat a recent event
   type now. **Customize buttons** lets you save up to 12 event types in order,
   one per row. Select **Ask for a value** for buttons like **Log mileage**.
   Tap **Log mileage…**, enter a reading such as `42,100 mi` and optional notes in the pop-up,
   then choose **Save entry**. Cancel leaves the timeline unchanged.
   This list is shared across devices and also appears on the
   Children page for that child. Save a blank list to restore automatic buttons.
   Right-click or press and hold a shortcut on the item timeline, then choose
   **Remove shortcut**. You can also remove it under **Customize buttons**.
   Past events stay intact. Removed types stay out of automatic suggestions across
   devices. **Restore hidden suggestions** clears those exclusions. To bring
   back a custom button and its value prompt, add it again in **Customize buttons**.
4. Use **Household only** for events that don't belong to a tracked item. Filter
   the timeline by item, event type, or an inclusive date range. Search by
   keyword in item names, event types, titles, notes, and readings.

Items and events can be edited in the UI. Archiving an item keeps its history
and prevents new events from being linked to it until it's restored. Permanent
item deletion requires clearing its linked events and relationships first.

To link two tracked items, open the first item's timeline and choose **Add
relationship**. For example, open a person's timeline, choose **Lives in**, and
select a house. The relationship appears on both timelines and can be removed
from either. Existing relationships are kept when an item is archived.

### Maintenance

Open **Maintenance → Add reminder** to choose a tracked item, event type, and
repeat interval in days, weeks, or months. For example, set **Filter change**
for your furnace to repeat every three months.

Hjem calculates the due date from the newest matching event that has already
happened, using the configured time zone. **Log completion** opens the normal
event form with the item and event type filled in. For a job already done,
enter when it happened. Reminders for archived items reappear when restored.
The home page shows up to five overdue reminders or reminders due within the
next two weeks, with shortcuts to log completion.

### Children

Open **Children** and choose **Add a child**, or edit an existing person's item
and change its type to **Child**. Changing the type keeps their timeline and
past entries. Only active items with the **Child** type appear here.

Choose a child and tap an activity to log it. Leave **Activity time** blank to
use the current time. Tap **Undo** on the latest save confirmation within ten
minutes to remove an accidental entry that hasn't been edited. If the same
child, activity and details are logged within a minute, choose **Log anyway**
to keep both or **Cancel** to leave the original entry alone.

With JavaScript enabled, the visible Children page checks for changes every
10 seconds and refreshes the summaries and timeline while preserving your
draft. **Today** shows the latest feed, diaper change and sleep state, plus
measured bottle volume, wet and dirty counts, total sleep and longest sleep.
Open **Care insights** for 7 or 30 days ending on the review date. Combined
diapers count as one change and contribute to both wet and dirty totals.

The sleep shortcut suggests **Woke up** or **Sleep started** based on the
current state. **Other activities** keeps the alternate action available.
Tap **Feeding** to log in one step, or open **Feeding details** to log a bottle
with an optional amount or nursing with the side. **Repeat Bottle** logs the
last measured bottle amount shown on the button for the selected child.
Open **Growth measurements** to log weight in pounds and ounces or height in
feet and inches. You can also use ounces, inches, kilograms, or centimeters
on their own. The **Growth** panel keeps the recorded units on the latest
reading and converts measurements for the trend and change. Measurements stay
editable like any other entry; readings the chart cannot parse are skipped.
Use **Review date** or **Previous day** to see the full
care timeline and totals for a past day. Sleep and awake durations show the
portion within that day, including stretches that cross midnight.

## MCP for agents

After starting or upgrading Hjem, configure a stdio MCP client to run this
command from the Compose project directory on the Docker host:

```sh
docker compose exec -T hjem hjem mcp
```

The client starts the command on demand. It uses the running container's
database and time zone, and does not open a new port. If your client runs from
another directory, pass `--project-directory /path/to/hjem` before `exec`.

| Tool | What it does |
| --- | --- |
| `search_items` | Find tracked people, children, pets, and things by name or type and return their IDs. |
| `search_timeline` | Find recorded events by keyword, item ID, event type, or local date range. |
| `get_care_summary` | Review one child's latest feed, diaper change, and weight and height measurements, today's counts, and sleep and awake stretches. |
| `add_item` | Create a tracked item with a name, type, and optional notes. |
| `add_event` | Record an event for an item ID, or explicitly pass `0` for a household-only event. |
| `update_event` | Correct an existing event's item, type, time, title, notes, or reading. Omitted fields keep their current values. |
| `delete_event` | Delete one event. |
| `update_item` | Correct an item's name, type, or notes. Omitted fields keep their current values. |
| `delete_item` | Delete an item with no linked events or relationships. Archive items with history instead. |

Only the search and summary tools are available by default. To let an agent
create, update, or delete records, use `docker compose exec -T hjem hjem mcp --allow-writes`.
Have the agent search for an item first and ask which one to use if names are
ambiguous. Every write tool requires a unique `request_id`; reuse it with the
same arguments on retry, and a reused ID with different arguments is rejected.
An omitted event time means now; to backdate, send an RFC3339 timestamp with an
offset, such as `2026-12-18T01:25:00-05:00`.

## Backup and restore

Create a consistent SQLite snapshot while Hjem is running and copy it off the
container. Use a new snapshot name each time. Keep snapshots private: they
contain the household log.

```sh
docker compose exec hjem hjem backup /data/hjem-backup.db
docker compose cp hjem:/data/hjem-backup.db ./hjem-backup.db
chmod 600 ./hjem-backup.db
```

Restore into a **new Compose project** so the running installation and its
volume are preserved. Use a new project name and an unused local port:

```sh
docker compose -p hjem-restore build
docker compose -p hjem-restore run --rm --no-deps -T --entrypoint sh hjem \
  -c 'tmp=$(mktemp /data/.restore.XXXXXX) && trap "rm -f \"$tmp\"" EXIT &&
      cat > "$tmp" && ln "$tmp" /data/hjem.db' < ./hjem-backup.db
HJEM_BIND=127.0.0.1 HJEM_PORT=8081 docker compose -p hjem-restore up -d
```

Open [http://127.0.0.1:8081](http://127.0.0.1:8081) and check that the expected
items and events appear. If Docker has no room for a second project network,
run `docker compose down` on the original project after copying the backup to
free its network while keeping its volume. Don't copy a database file over a
running instance.

## Develop locally

With Go 1.26 or newer:

```sh
go run .
go test ./...
```

Outside Docker, `HJEM_ADDR` defaults to `127.0.0.1:8080`, and `HJEM_DB`
defaults to `hjem.db` in the working directory.

## License

Hjem is released under the MIT License. See [LICENSE](LICENSE).
