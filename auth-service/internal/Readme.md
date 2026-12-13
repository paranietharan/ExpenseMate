# Auth Service

## Public Endpoints (via API Gateway `/api/auth/...` or `/auth/...`)

- `POST /register` — Register user and issue verification OTP
- `POST /register/verify` — Verify email registration OTP
- `POST /login` — Authenticate credentials / initiate MFA challenge
- `POST /login/select-mfa` — Choose `"totp"` or `"email"` MFA method
- `POST /login/verify` — Verify MFA code (with replay & attempt protection)
- `POST /mfa/totp/setup` — Generate TOTP secret & `otpauth://` URI
- `POST /mfa/totp/enable` — Verify TOTP code and store AES-GCM encrypted secret
- `POST /mfa/totp/disable` — Disable TOTP (requires password confirmation)
- `POST /mfa/email/setup` — Send Email MFA setup OTP
- `POST /mfa/email/enable` — Enable Email MFA
- `POST /mfa/email/disable` — Disable Email MFA (requires password confirmation)
- `POST /logout` — Invalidate current session
- `GET /status` — Return current authenticated user profile & MFA status
- `POST /password-reset/request` — Request password reset OTP
- `POST /password-reset/verify` — Reset password and revoke all active sessions
- `POST /password/change` — Change password, revoke old sessions, and rotate current session
- `POST /profile/change-name` — Update display name
- `POST /profile/change-avatar` — Update validated HTTP(S) avatar URL
- `POST /profile/change-email/request` — Request email address change OTP
- `POST /profile/change-email/verify` — Verify email change and update active sessions
- `GET /friends/search?email=...` — Search verified non-blocked user
- `POST /friends/request` — Send friend request
- `POST /friends/accept` — Accept friend request transactionally
- `POST /friends/reject` — Reject pending friend request
- `POST /friends/block` — Block user and clean up relationships
- `POST /friends/unblock` — Unblock user
- `GET /friends/list` — List friends
- `GET /friends/blocked` — List blocked users
- `GET /friends/requests` — List incoming pending friend requests

## Internal & Health Endpoints

- `GET /internal/users/resolve?email=...` — Service-to-service user lookup (protected by `X-Internal-Token`, blocked at gateway)
- `GET /health` — PostgreSQL & Redis readiness check
