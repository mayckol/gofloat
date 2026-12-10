# Demo UI walkthrough

A guided tour of the demo web UI, one short tour per idea. Each step says what to click and what you
should see. Start the stack first ([Quick start](../README.md#quick-start)), then open
<http://localhost:8080/demo/> (<http://localhost:8080/> leads there too).

The page calls the real API through nginx, as the role picked in the header, with that role's demo key.
The key stays on the demo server: the browser only sends the role name. The demo checks nothing itself,
so every answer you see, including the errors, is the API's.

![Reporting a new location for Demo Cygnus: the ship glides to the clicked spot](assets/demo-report-location.gif)

## The page

| Part | Where | What it holds |
|---|---|---|
| Role picker | Header, "Calling the API as" | Viewer, Operator, Tracker, Fleet admin, Admin; the line next to it says what the role may see and do |
| Map | Left | Public ports (teal), the private warehouse `DEMO-WH01` (amber, only for roles that may see it), vessels (ships), a cargo's route (dashed red) |
| Details panel | Right, top | Whatever you opened last: a vessel, a cargo or a facility, with the forms the role may use |
| Lists | Right, below | Vessels, Cargoes and Facilities (folded; click "Facilities" to open it), each with a "+" button when the role may create one |

The vessel list refreshes every 5 s, so a change made anywhere (this page, Swagger UI, `curl`) shows up on
the map by itself.

## Tour 1: the same data, two views (Q34)

1. Pick **Tracker**. `Demo Cygnus` is on the map at sea; the vessel list shows its coordinates.
2. In **Cargoes**, click **Coffee beans** (`in_transit`). The dashed route USNYC → NLRTM appears, a ghost
   ship replays the voyage once, and the panel shows the history: positions with coordinates, a manual
   entry marked `corrected`, its `correction`, and an `internal` entry.
3. Pick **Operator**, then click **Coffee beans** again. `Demo Cygnus` is gone from the map (a customer
   never sees a position at sea), and the history lists only milestones: created, in_transit, departure
   USNYC and the correction, at sea. No coordinates, no internal entry, not the corrected entry.

   ![The demo UI as the operator: no vessel at sea on the map and a history of milestones](assets/demo-customer-view.jpeg)
4. Pick **Viewer**. The cargo list is empty: the viewer owns no cargo and never sees another client's.
   `Demo Aurora` shows no facility, because `DEMO-WH01` belongs to the operator: the API answers
   `facility_code: null`, as for a vessel at sea, so the page says "at sea or at a facility this role may
   not see".

## Tour 2: move a vessel and watch it glide

1. Pick **Fleet admin** (or **Tracker**).
2. In **Vessels**, click **Demo Cygnus**. The details panel opens with its capacity, location, version, the
   sea conditions at its position (live wave height from the Open-Meteo Marine API) and, below, the
   **Report location** form (`PUT /vessels/{id}/location`).
3. Click anywhere at sea on the map. The hint at the top of the map says it: the click fills the latitude
   and longitude boxes of the open form. To dock it instead, pick a facility in the select.
4. Click **Report location**. A green "Location reported" banner appears, the version goes up by one, and
   the ship turns and glides to the new spot, leaving a fading wake. The sea conditions update too.

## Tour 3: a cargo's whole life

1. Pick **Operator**. Click **+ Book cargo** in **Cargoes**.
2. Fill **Description** and **Weight (t)**, pick a **Vessel**, **From** and **To**, and click **Book**.
   The new cargo opens as `pending`. The form sent an `Idempotency-Key`: a retried booking returns the same
   cargo instead of a second one. Below the history, **Edit** changes the description, weight, vessel,
   **From** and **To** while it is `pending` (`PATCH`, with `If-Match`); in transit only the description.
3. Click **Move to in_transit**, then **Move to delivered**. Each step adds a status entry to the history
   and one status event, which the worker publishes to Kafka and the audit consumer stores.
4. Open **Machine parts** (`pending`) and click **Cancel booking**. It becomes `cancelled`, and its
   status, cancel and edit actions disappear: a closed cargo changes no more. The tracking form stays, so
   you can see the API refuse a new entry (Tour 5).

## Tour 4: tracking entries and corrections

1. Pick **Tracker** and open **Coffee beans**.
2. Below the history, in **Add a tracking entry**, write a **Note**, choose a **Visibility** (`internal` or
   `customer`; only internal roles get the choice) and optionally a location under **Where**, then click
   **Add entry**. It lands at the end of the history.
3. On a manual entry that is not corrected yet, open **Correct this entry**, write **Why it was wrong**,
   and click **Send correction**. The old entry is marked `corrected`; the correction keeps its time (Q41).
4. Pick **Operator** and open the same cargo: an `internal` entry you added is not there; a customer one is.

## Tour 5: the API saying no

The forms send what you type and the version the page last read as `If-Match`, so the API's rules show
up next to the form, with the problem's status, code and field errors.

| Try | You see |
|---|---|
| Book a cargo heavier than the vessel's free capacity | `422 vessel.over_capacity` |
| Type letters in a weight or a coordinate | `422 validation.failed` with the field |
| Open a vessel in two tabs, save it in one, then save the other | `412 precondition.failed` (stale version) |
| Add a tracking entry to a delivered or cancelled cargo | `409 tracking.cargo_closed` |
| Delete a vessel that carries pending or in-transit cargo | `409 vessel.has_active_cargo`, the vessel stays |
| Lower a vessel's capacity below the cargo it carries | `422 vessel.capacity_below_load` |

The page only shows the buttons a role may use. The API still checks every call: a call made without the
permission (for example with `curl` as the viewer) answers `403 auth.forbidden`.

## Tour 6: vessels and facilities

1. Pick **Fleet admin**. Click **+ Register vessel**, give a **Name** and **Capacity (t)**, optionally click
   a spot on the map (or pick a facility) for its first location, and click **Register**. A new ship appears.
2. In its details, change the name or capacity and click **Save** (`PATCH`, with `If-Match`).
3. Click **Delete vessel** and confirm. The vessel leaves the list and the map but stays readable with its
   history (soft delete).
4. Open **Facilities**, click **+ Add facility**, fill **Code**, **Name** and **Kind**, click the map for
   its **Coordinates**, and click **Add facility**. A new port marker appears.
5. Open the facility and click **Deactivate**: it can no longer be used in a new location. **Reactivate**
   brings it back.

## What each role can do

| Role | In the demo UI |
|---|---|
| Viewer | Read: vessels without coordinates and public ports. No cargo (it cannot book). |
| Operator | Book, edit and cancel its own cargo; move it `pending` → `in_transit` → `delivered`; add tracking entries and correct the manual entries it sees (its own, and the platform's marked `customer`). Sees vessels only at facilities it may see. |
| Tracker | Every cargo and coordinate; report vessel locations; move cargo status; add internal or customer tracking entries and correct manual ones. |
| Fleet admin | Every cargo and coordinate; register, edit, move and soft-delete vessels; add, deactivate and reactivate facilities. |
| Admin | All of the above. |

To start again from the seeded data: `make docker-down && docker compose down -v && make docker-run`.
