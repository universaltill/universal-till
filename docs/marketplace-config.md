# Marketplace Configuration Guide

## Quick Reference

Universal Till can connect to different marketplace endpoints for plugin installation:

| Environment | Port | Endpoint | Use Case |
|-------------|------|----------|----------|
| **Mock** | 8082 | http://localhost:8082 | Local development & testing |
| **Production** | 8081 | http://localhost:8081/api or https://cloud.universaltill.com/api | Production use |
| **Custom** | Any | Custom URL | Self-hosted marketplace |

`marketplace.universaltill.com` still answers too — it's the legacy default
baked into tills packaged before 2026-07-20 and is kept alive indefinitely for
that fleet. New installs default to `cloud.universaltill.com` (ADR-0018).

# Marketplace Configuration Guide

## Quick Reference

Universal Till is a **client application** that connects to a marketplace for plugin installation. Configuration is stored in a single file: **`pos.env`**

| Environment | Config File | Use Case |
|-------------|-------------|----------|
| **Production** | `pos.env` | Created during installation |
| **Development** | `pos.env.dev` | Local development (not committed) |
| **Testing** | `pos.env.test` | Automated tests |

## Configuration Methods

### Method 1: Installation Config (Production/Client Use)

On first installation, Universal Till creates `pos.env`:

```bash
# First-time setup
cp pos.env.example pos.env
nano pos.env  # Edit with your settings

# Run
./bin/unitill-pos
# Loads: pos.env
```

**For different marketplace endpoints:**

```bash
# Production marketplace
UT_MARKETPLACE_ENDPOINT_URL=https://cloud.universaltill.com/api

# Local/self-hosted marketplace
UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8081/api

# Mock marketplace (development)
UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8082
```

### Method 2: Development Override

For development, use a separate config file:

```bash
# Use development config
UT_ENV_FILE=pos.env.dev ./bin/unitill-pos

# Or use the dev script (automatically sets UT_ENV_FILE)
./scripts/dev.sh
```

### Method 3: Environment-Specific Files (Recommended)

Edit `pos.env.dev`:

```bash
# For mock marketplace (local testing)
UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8082
UT_MARKETPLACE_CLIENT_ID=pos-client

# For production marketplace
UT_MARKETPLACE_ENDPOINT_URL=https://cloud.universaltill.com/api
UT_MARKETPLACE_CLIENT_ID=your-client-id
```

Then run with:
```bash
./scripts/dev.sh
```

### Method 2: Environment Variables (One-time)

```bash
# Mock marketplace
export UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8082
export UT_MARKETPLACE_CLIENT_ID=pos-client

# Run
./bin/unitill-pos
```

### Method 3: Command Line (Quick Testing)

```bash
UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8082 \
UT_MARKETPLACE_CLIENT_ID=pos-client \
./bin/unitill-pos
```

## Development Workflow

### Testing with Mock Marketplace

1. **Start mock marketplace:**
   ```bash
   go run scripts/mock-marketplace/main.go
   ```
   Mock marketplace runs on `:8082` with 3 sample plugins

2. **Start POS (in another terminal):**
   ```bash
   ./scripts/dev.sh
   ```
   POS runs on `:8080`, connects to mock on `:8082`

3. **Access:**
   - POS: http://localhost:8080
   - Plugin Store: http://localhost:8080/plugins/store
   - Mock Marketplace: http://localhost:8082

### Testing with Real Marketplace

1. **Update configuration:**
   ```bash
   # In pos.env.dev
   UT_MARKETPLACE_ENDPOINT_URL=http://localhost:8081/api  # or production URL
   ```

2. **Start your marketplace server on :8081**

3. **Start POS:**
   ```bash
   ./scripts/dev.sh
   ```

## Authentication

The till has no marketplace client secret. Browsing the catalogue needs no
credential; requests that act for a store (for example a paid plugin's
download token) carry the till's ADR-0116 device credential, which
enrolment sets up (`UT_MARKETPLACE_MERCHANT_TOKEN` overrides it). The old OAuth2
client-credentials flow (`UT_MARKETPLACE_CLIENT_SECRET`, a merchant token
from `/v1/auth/merchant-token`) was retired by the cloud under ADR-0120 and
removed from the till in ut-docs#3577. `UT_MARKETPLACE_CLIENT_ID` stays: it
is the merchant id the till names in its requests.

## Plugin downloads

Plugin bundles are fetched only from the marketplace origin: the till refuses a
bundle URL, or a redirect, that names any other scheme, host or port
(ut-docs#7798), so a network that allows the marketplace can always update plugins.

## Troubleshooting

### "Connection Refused" Errors

```
dial tcp 127.0.0.1:8081: connect: connection refused
```

**Solutions:**
1. Check if marketplace is running: `nc -z localhost 8081`
2. Verify `UT_MARKETPLACE_ENDPOINT_URL` points to correct port
3. For mock testing, ensure mock is running on :8082
4. Check firewall/network settings

### Environment Not Loading

If POS doesn't pick up `pos.env.dev`:
```bash
# Load manually
export $(grep -v '^#' pos.env.dev | grep -v '^$' | xargs)
make build && ./bin/unitill-pos

# Or use helper script
./scripts/dev.sh
```

### Wrong Port Configuration

If you see `127.0.0.1:8081` in logs but want to use mock:
```bash
# Check what's loaded
echo $UT_MARKETPLACE_ENDPOINT_URL

# Should output: http://localhost:8082 (for mock)

# If not, reload environment
source <(grep -v '^#' pos.env.dev | grep -v '^$' | sed 's/^/export /')
```

## Port Assignments

| Service | Default Port | Configurable Via |
|---------|--------------|------------------|
| POS Application | 8080 | `UT_LISTEN_ADDR` |
| Production Marketplace | 8081 | N/A (external) |
| Mock Marketplace | 8082 | Hardcoded in `scripts/mock-marketplace/main.go` |

## Security Notes

- **Production**: HTTPS only; the device credential is the till's only
  marketplace secret and is never logged
- **Never commit** production credentials to version control
- Use environment-specific `.env` files (`.gitignore`'d)

## Advanced: Dev Mode Override

Enable dev mode to use a local marketplace override:

```bash
UT_DEV_MODE=true
UT_MARKETPLACE_DEV_OVERRIDE_URL=http://localhost:9000
```

This overrides the production endpoint only when dev mode is active.
