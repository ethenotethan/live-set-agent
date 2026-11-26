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
3. **The next track comes from the library first.** The server looks for a track this set has not played,
   one tempo step closer to the goal. Only when nothing fits does it ask a music provider to make the
   requested track, which then joins the library for everyone.
4. **The mixer brings it in.** Each track's tempo and beat are measured from the audio. The next track is
   matched to the one playing, started on its beat, crossfaded over 32 beats, then eased back to its own tempo.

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

## Tests

```bash
cd backend && go test ./...      # needs ffmpeg; starts a throwaway Postgres
cd frontend && npm run build     # typecheck and build
```

The backend tests cover two-user isolation at the database level, encryption of stored values,
reflections, generation, the library picker, bucket storage, tempo measurement, and billing against a
stand-in for Stripe (checkout, the portal, webhook signatures, out-of-order events).

## State of things

- Tested end to end in a headless browser with a stand-in inference server and synthetic tracks:
  sign-in, starting a set, camera tracking, reflections, beat-matched mixing and goals.
- Not yet run against real services: Google sign-in, a real inference endpoint, Lyria, a real bucket,
  Stripe, and the Fly and Vercel deploys.
- Tempo measurement is tested on synthetic drum tracks; real music will be less exact.
