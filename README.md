# Live Set Agent

Turn your camera on, pick a goal, and music moves the room toward it: make us dance, make us sad,
make us happy, or any sentence you type.

- **`backend/`** is a Go API with Postgres.
- **`frontend/`** is a TypeScript React app.
- **`plan.html`** is the original design document. The first prototype (Python) is in the git history.

## How it works

1. **The browser tracks the camera.** A pose model runs on the user's device and logs, once a second, how
   many people there are, how much they move and whether hands are up. No video leaves the device.
2. **A snapshot is summarised.** About every 45 seconds, and whenever a track starts or the goal changes,
   the browser sends one still frame and a digest of that log. The server makes one model call and gets
   back a description of the scene and a request for the next track. This is a fixed pipeline, not an
   agent: the steps never change, so each snapshot is one bounded call.
3. **The next track comes from the library first.** Every track is stored with its measured tempo, the
   goal it was made for, its energy (low, medium or high), its mood in a few words, and whether it has
   singing. The server takes the tracks this set has not played recently, that the listener has never marked
   "not for me", and that are within 8 BPM of one tempo step toward the goal. It rules out any with
   singing when the listener asked for none, and any at the opposite end of the energy scale from what
   the last check-in asked for. The rest are ranked on energy, goal, mood, vocals and tempo, and the
   best one plays. A track a session has already played may come round again once ten others have
   played since. Only when nothing is left does it ask a music provider to make the requested track,
   which then joins the library for everyone.
4. **The mixer brings it in, the way a DJ would.** As each track is stored, the server measures its
   tempo and beat, its key (placed on the Camelot wheel), where its bars begin, and where its
   eight-bar phrases begin. The mixer works from those:
   - **Beatmatching.** Both tracks at one tempo with beats together. A track is sped up or slowed by at
     most a semitone's worth, because without time-stretching a change of speed is a change of pitch.
   - **Phrasing.** A transition starts on the playing track's phrase boundary, and the new track starts
     from the first beat of its first bar. A skip uses the next bar instead of waiting.
   - **Harmonic mixing.** Two keys mix when they are the same, relatives, or a fifth apart. The speed
     change's effect on the key is allowed for, and keys that clash are never left playing together.
   - **EQ.** The new track comes in without its bass, and the bass changes hands in one beat.
   - **Levels.** Every track is brought to the same loudness, and a limiter catches the peaks.

   From those it picks a transition: a **blend** (tempos match, keys mix: eight bars together); a
   **swap** (tempos match, keys clash: only the new track's hi-hats ride, then the two change places on
   the "one"); and, when the tempos are too far apart to match, an **echo-out** for calm music, a **cue
   stutter** for high energy, a **scratch** for hip hop and its relatives, or a **brake** otherwise.
   The picker also prefers a next track whose key mixes with the one playing.

## The screens

There are four: sign in, pick a goal, the session, and the account page. `docs/mockup.html` is the
design they were built from. The session shows the track, play controls, like and "not for me", an
energy nudge, how close the room is to the goal, the camera, and what is up next. The working detail
(mixer decks, the tracker's numbers, the last check-in, the library) is folded away under "Under the hood".

The product name and the goal presets' labels live in `frontend/src/brand.ts`; the presets themselves
(what each one asks the music to do, and its tempo range) are in `backend/internal/reflect/prompt.go`.

## Run it on your machine

Needs Go 1.26, Node 22 and `ffmpeg`. Nothing else has to be installed or configured:

```bash
cd frontend && npm install && npm run build
cd ../backend && go run ./cmd/server
```

Open http://127.0.0.1:8770 and choose "Continue on this computer".

With no settings, the server starts its own Postgres under `backend/data/`, signs you in without an
account, keeps tracks on disk, and uses the `claude` command for reflections if it is installed. Add
audio files in the Track library panel to give the mixer something to play.

For frontend work, run `npm run dev` in `frontend/`; it serves the page and forwards `/api` to the Go server.

## The pieces you can swap

Each of these is one interface with interchangeable backends, chosen by settings (see `.env.example`).

| Piece | Interface | Backends |
| --- | --- | --- |
| Inference | `reflect.Engine` | Any OpenAI-compatible endpoint (`INFERENCE_BASE_URL`, `INFERENCE_MODEL`, `INFERENCE_API_KEY`); the local `claude` command |
| Music | `music.Provider` | Lyria on the Gemini API (`GEMINI_API_KEY`); Suno through the local `claude` command; none |
| Track storage | `blob.Store` | A folder on disk; any S3-compatible bucket (Cloudflare R2, Google Cloud Storage, AWS S3) |

To add a backend, implement the interface in a new file and add it to that package's `Select` or `Open`.

Suno is for one person's own machine only: its terms do not allow offering it to other people.

## Genre, and songs about the listener

- **Genre is open.** With nothing asked for, the check-in may choose any kind of music and change it
  between tracks when that serves the goal. A listener can name a kind of music instead; the check-in
  then stays within it, and the picker only offers tracks of that kind.
- **"Sing about this moment".** A listener can ask for a song about themselves: how they look, their
  mood, what they are doing. Only for that request, the lyrics may describe the person in view. Three
  limits stay: no name and no guessing at age, ethnicity, health or weight; nothing unkind, sexual, or
  rating how attractive someone is; and when more than one person is in view, people are mentioned only
  in general terms, because the others did not ask.
- **Those songs are private.** A personal track is marked as belonging to the listener who asked for
  it. Row-level security hides it from every other user, so it cannot be listed, played or picked for
  anyone else. Its lyrics are not copied into the tracks table; they stay in the check-in, which is encrypted.

## The animation

Behind the track that is playing is one continuous picture, drawn in the browser on the graphics
card (`frontend/src/visuals`). It never cuts or repeats. Three things drive it:

- **The music**: bass swells the shapes, treble adds sparks, and each beat sends out a pulse (the
  beat comes from the track's measured tempo, not a guess from the sound).
- **The room**: the more people move the faster it flows; each person the camera sees is a glow
  that follows them, and hands in the air brighten it. With the camera off it follows the music alone.
- **The track**: its key sets the colours (neighbouring keys on the Camelot wheel are neighbouring
  hues, so tracks that mix well look related), its energy the pace and detail, its mood the warmth.
  A new track's look drifts in over a few seconds.

Hover it for a full-screen button. It uses only numbers already in the browser, so nothing more is
sent anywhere. People who ask their system for reduced motion get it without the flashes and sparks.

## Cameras

The session's Camera card has a picker. It lists the cameras plugged into the computer, and any
network cameras saved on the account.

**A room camera, such as a TP-Link Tapo.** A network camera speaks RTSP, which browsers cannot play.
A small bridge program on the same network, [go2rtc](https://github.com/AlexxIT/go2rtc), turns it into
WebRTC, and the browser connects to the bridge directly. The picture never passes through this server.

1. In the camera's own app, switch its stream on. For a Tapo: camera settings → Advanced Settings →
   Camera Account, and create a username and password. Note the camera's IP address under Device Info.
2. Download go2rtc for your computer from its releases page, and beside it make a `go2rtc.yaml`:

   ```yaml
   api:
     listen: "127.0.0.1:1984"   # only this computer can reach the bridge
     origin: "*"                # lets the page ask for the picture
   streams:
     tapo: "rtsp://CAMERA_USER:CAMERA_PASSWORD@CAMERA_IP:554/stream2"
   ```

   `stream2` is a Tapo's lighter picture, which is plenty for tracking; `stream1` is full resolution.
3. Start it: `./go2rtc -config go2rtc.yaml`.
4. In a session, open "Network cameras on your account", give it a name, and enter
   `http://127.0.0.1:1984/api/webrtc?src=tapo`.

The camera's name and address are saved on the account, encrypted, where only that user can see them,
so it is there in any browser they sign in on. The camera's password stays in `go2rtc.yaml` on their own
machine: an address with a password in it is refused. Because the address points at their own network,
the camera only works from a computer on that network.

## Data and privacy

- **Sign-in** is with Google. Sessions are a random cookie; only its hash is stored.
- **Row-level security.** Every request runs its queries as the role `app_rls` with the signed-in user's
  id set for that transaction (`db.WithUser`). Postgres policies then limit each query to that user's own
  sets, reflections and plays. The track library is shared and readable by any signed-in user.
- **Encryption at rest.** Email, name, goals, the session story and every reflection are encrypted with
  AES-256-GCM (`DATA_KEY`) before they are stored, so a copy of the database does not hold them in the
  clear. Turn on your database host's disk encryption as well.
- **Camera frames** are sent only with a snapshot, used for that one model call, and not stored.

The database role in `DATABASE_URL` should not be a superuser. Superusers bypass row-level security;
the server's own sign-in queries rely on being the table owner, not on bypassing it.

## Google sign-in

Sign-in uses Google's standard flow (OpenID Connect, with PKCE and a nonce). The account is keyed by
Google's permanent id for the person, never by email address, and only accounts with a verified
email are accepted.

To turn it on, create an OAuth client in the Google Cloud console:

1. Open **APIs & Services → OAuth consent screen**. Choose External, give the app a name and your
   email, and add yourself as a test user. No extra scopes are needed.
2. Open **APIs & Services → Credentials → Create credentials → OAuth client ID**, type **Web application**.
3. Under **Authorized redirect URIs** add the address for each place it runs:
   - on your machine: `http://127.0.0.1:8770/api/auth/google/callback`
   - hosted: `https://<your-site>/api/auth/google/callback`
4. Copy the client ID and client secret into `backend/.env` as `GOOGLE_CLIENT_ID` and
   `GOOGLE_CLIENT_SECRET` (or set them as Fly secrets when hosted).

Restart the server and the sign-in page shows "Sign in with Google". Open the site at exactly the
address in `PUBLIC_URL` (`http://127.0.0.1:8770` by default, not `localhost`), because Google sends
the browser back to that address and the sign-in cookie belongs to it.

While the consent screen is in testing, only the test users you list can sign in.

## Database migrations

The schema's history is in `backend/internal/db/migrations/`, one numbered pair of files per change:
`NNNNNN_name.up.sql` applies it and `NNNNNN_name.down.sql` undoes it. They are run by
[golang-migrate](https://github.com/golang-migrate/migrate) and compiled into the server, so a release
always carries exactly the migrations it was built with.

```bash
cd backend
scripts/new-migration.sh add_track_ratings   # creates the next pair of files
DATABASE_URL=... go run ./cmd/server migrate up        # apply what has not run
DATABASE_URL=... go run ./cmd/server migrate down 1    # undo the last one
DATABASE_URL=... go run ./cmd/server migrate version
```

How they run:

- **On a deploy**, Fly runs `server migrate up` as a release step before the new version takes traffic.
  If it fails, the release stops and the old version keeps serving.
- **A hosted server never migrates as it starts.** It checks that the schema is exactly the one it was
  built for and refuses to start otherwise.
- **On your own machine** there is no release step, so the server migrates when it starts.
- **Two releases cannot migrate at once**: the tool holds a Postgres advisory lock while it works.

Rules for writing one:

- Never edit a migration that has run anywhere. Fix a mistake with a new migration.
- Wrap each file in `begin; ... commit;` so it applies whole or not at all, and keep the
  `set local lock_timeout`, so a migration gives up instead of queueing behind a long query and
  blocking every request behind it.
- Write the down file and make it a true undo. The tests apply every migration, undo them all back to
  an empty database, and apply them again.
- Keep the running version working while a release rolls out. To rename or remove a column, add the
  new one in one release, move the code over, and drop the old one in a later release.

If a migration fails half-way outside a transaction, the schema is marked dirty and the server will
not start. Repair it by hand, then run `migrate force <version>` to record where it now stands.

## Billing

Set `STRIPE_SECRET_KEY`, `STRIPE_PRICE_ID` and `STRIPE_WEBHOOK_SECRET` and a Stripe subscription is
required to start a set; leave them unset and everything is free. Subscribing and managing a
subscription happen on Stripe's own pages, so no card details touch this server. Stripe's webhooks are
the only thing that changes a user's subscription status: each is checked against its signature, and
signed-in users have no write access to their own row.

In Stripe, create a recurring price and a webhook endpoint at `https://<your-site>/api/billing/webhook`
for `checkout.session.completed` and the three `customer.subscription.*` events. Turn on the customer
portal in Stripe's settings so "Manage subscription" works.

## Limits

One set may run `REFLECT_LIMIT` reflections (default 80) and have `GENERATE_LIMIT` tracks generated
(default 15). After that it keeps playing what the library holds.

## Deploying

The frontend goes on Vercel and the API on Fly.io. Vercel forwards `/api/*` to Fly, so browsers only
talk to one address and cookies work without cross-site settings.

1. **Fly.** In `backend/`: set `app` in `fly.toml`, run `fly launch --no-deploy --copy-config`, then
   `fly secrets set` every required value from `.env.example`.
2. **Vercel.** Import this repository with the root directory set to `frontend`. Put your Fly app's
   address in `frontend/vercel.json`.
3. **Google.** Create an OAuth client and add `https://<your-site>/api/auth/google/callback` as a
   redirect address.
4. **Deploys on merge.** Add `FLY_API_TOKEN` to this repository's secrets. A merge to `main` then runs
   the tests and deploys the API (`.github/workflows/deploy.yml`); Vercel deploys the frontend itself.

## Admin dashboard and access control

Account → **Admin dashboard** shows, across every account: users (total, new, active), listening
time and sessions, cost by period and by day (check-ins plus generated tracks), the library and how
much of what is played was reused, the generation queue, and a row per account. The button and the
page exist only for people who have been given access.

**Who may see it is data, not configuration.** Four tables (migration `000009`):

| Table | Holds |
| --- | --- |
| `roles` | `admin`, `analyst` |
| `permissions` | `admin.overview.read`, `admin.roles.manage` |
| `role_permissions` | what each role allows: `admin` both, `analyst` reading only |
| `user_roles` | who holds which role, who granted it, and when |

Code asks whether a user holds a *permission* (package `access`), never whether they are an admin,
so what a role allows can change in a migration without touching code.

**The first admin is made from the command line**, after they have signed in to the app once:

```sh
# hosted
fly ssh console -a live-set-agent-admin -C "/admin grant you@example.com admin"
# on your own machine, with the API server running
cd backend && go run ./cmd/admin grant dev:local admin
```

After that, an admin gives and takes roles in the People table on the dashboard. `admin roles` lists
who holds what; `admin revoke <who> <role>` takes one away. Nobody can take their own role away in
the app.

**It is a separate service.** `cmd/admin` is its own program with its own Fly app
(`backend/fly.admin.toml`); the listener-facing API has no admin endpoints. The page reaches it at
`/admin-api/*`, which Vercel forwards. It shares the database and the sign-in cookie, so an admin
signs in once, in the app. Its queries run as the database role `app_admin`, which can read across
accounts and change `user_roles`, and nothing else. On your own machine the API server serves
`/admin-api` too, so there is one thing to start.

It reports counts, times and costs. It never opens what a camera saw, a goal, a story or a lyric;
the only personal detail on it is each account's email address. Cost is an estimate: check-ins use the
token prices in `INFERENCE_PRICE_IN` and `INFERENCE_PRICE_OUT` (zero if those are not set), and each
generated track is counted at `MUSIC_PRICE_USD` (default 0.08).

To set the admin service up on Fly, once:

```sh
cd backend
fly apps create live-set-agent-admin
fly secrets set -a live-set-agent-admin DATABASE_URL=... DATA_KEY=... PUBLIC_URL=https://your-site   # the API's values
fly deploy --config fly.admin.toml
```

Merges to main deploy it after the API from then on.

## Running more than one server

The API keeps nothing in memory that a request depends on, so it can run on any number of machines
behind the load balancer: `fly scale count 3`.

| What | Where it lives |
| --- | --- |
| Sign-in sessions, sets, check-ins, plays | Postgres |
| Tracks being generated | the `generations` table in Postgres |
| "A check-in is running for this set" | `sets.reflecting_until` in Postgres |
| Audio | the bucket |

Making a track takes minutes, so it is a row in `generations`, not a goroutine tied to one request.
Each server runs `WORKERS` workers (default 2) that claim rows with `for update skip locked` and a
90-second lease they renew while they work. If a server dies, its lease runs out and another server
makes the track; a row is tried twice at most, so a fault cannot keep paying a provider. A server told
to stop gets five minutes (`kill_timeout`) to finish what it is making, and puts back what it cannot.

To keep generation off the machines that answer requests, run a second Fly process group from the
same image with `WORKERS=0` on the web group; nothing else changes, because the table is the queue.

## Tests

```bash
cd backend && go test ./...      # needs ffmpeg; starts a throwaway Postgres
cd frontend && npm run build     # typecheck and build
```

The backend tests cover Google sign-in against a stand-in for Google (the full flow, and every way a
sign-in should be refused: a forged state, a wrong code, an unverified email, and a token that is
expired, replayed, for another app, or signed by someone else), migrations (file naming, and a full apply, undo and re-apply), two-user isolation at the database level, encryption of stored values,
reflections, generation, the library picker, bucket storage, tempo measurement, and billing against a
stand-in for Stripe (checkout, the portal, webhook signatures, out-of-order events).

## State of things

- Tested end to end in a headless browser with a stand-in inference server and synthetic tracks:
  sign-in, starting a set, camera tracking, reflections, beat-matched mixing and goals.
- Not yet run against real services: Google sign-in, a real inference endpoint, Lyria, a real bucket,
  Stripe, and the Fly and Vercel deploys.
- Tempo measurement is tested on synthetic drum tracks; real music will be less exact.
