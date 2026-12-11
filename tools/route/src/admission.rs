//! Minimum atomic local admission reservations for concurrent automatic launches.
//!
//! This is local workspace/core coordination only. It is not distributed
//! cross-machine locking and cannot enforce a provider-side global cap.

use std::fs::{self, DirBuilder, File, OpenOptions};
use std::io::Write;
use std::os::fd::AsRawFd;
use std::os::unix::fs::{DirBuilderExt, MetadataExt, OpenOptionsExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use crate::digest;
use crate::remainder;

pub const MAX_RESERVATION_RECORD_BYTES: usize = 32 * 1024;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum ReservationState {
    Reserved,
    Active,
    Uncertain,
    Settled,
    Failed,
    Released,
}

impl ReservationState {
    fn is_terminal(&self) -> bool {
        matches!(
            self,
            ReservationState::Released | ReservationState::Settled | ReservationState::Failed
        )
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Limits {
    #[serde(default)]
    pub total: Option<u32>,
    #[serde(default)]
    pub per_repository: Option<u32>,
    #[serde(default)]
    pub per_pool: Option<u32>,
    /// Optional explicit checkout occupancy cap. Independent of the always-on
    /// one-writer-per-canonical-checkout exclusion.
    #[serde(default)]
    pub per_checkout: Option<u32>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Reservation {
    pub schema: String,
    pub reservation_id: String,
    pub task_id: String,
    pub assignment_id: String,
    pub role: String,
    pub template: String,
    /// Primary pool key retained for compatibility with existing readers.
    pub pool_key: String,
    /// Every demonstrated constrained pool held atomically by this reservation.
    #[serde(default)]
    pub pool_keys: Vec<String>,
    pub policy_revision: String,
    pub template_revision: String,
    pub state: ReservationState,
    #[serde(default)]
    pub estimate: Option<Estimate>,
    #[serde(default)]
    pub repository: Option<String>,
    #[serde(default)]
    pub checkout: Option<String>,
    /// Effective caps frozen at admission. Commit rechecks these persisted
    /// values; omitted command-line flags can never weaken them.
    #[serde(default)]
    pub limits: Limits,
    /// Template occupancy frozen from the policy or the reserve flag.
    /// Commit rechecks this value; a later caller cannot omit it.
    #[serde(default)]
    pub template_limit: Option<u32>,
    /// True only when reserve read a policy file. Commit of such a receipt
    /// must reread that current file; a revision string alone is not authority.
    #[serde(default, skip_serializing_if = "is_false")]
    pub policy_governed: bool,
    /// Canonical path of the policy file reserve read. A later file with the
    /// same bytes is not that source.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub policy_source: String,
    /// Explicit fixed-argv admission. Fixed launches have no installed template;
    /// their template revision is the verified argv digest instead.
    #[serde(default, skip_serializing_if = "is_false")]
    pub fixed_command: bool,
    /// Dispatch attempt that moved this receipt to uncertain. A later attempt
    /// cannot reuse that reply as permission to launch.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub dispatch_claim: String,
    pub created_at: String,
    pub updated_at: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Estimate {
    pub amount: f64,
    pub unit: String,
}

impl Estimate {
    pub fn valid(&self) -> bool {
        self.amount.is_finite()
            && self.amount >= 0.0
            && !self.unit.is_empty()
            && self.unit.len() <= 64
            && !self.unit.chars().any(char::is_control)
    }
}

#[derive(Debug, Clone)]
pub struct ReserveRequest {
    pub task_id: String,
    pub assignment_id: String,
    pub role: String,
    pub template: String,
    pub pool_key: String,
    pub pool_keys: Vec<String>,
    pub policy_revision: String,
    pub template_revision: String,
    pub estimate: Option<Estimate>,
    pub repository: Option<String>,
    pub checkout: Option<String>,
    pub limits: Limits,
    pub template_limit: Option<u32>,
    pub policy_governed: bool,
    pub policy_source: String,
    pub fixed_command: bool,
}

#[derive(Debug, Clone, Default)]
pub struct ReleaseIdentity {
    pub assignment_id: Option<String>,
    pub role: Option<String>,
    pub template: Option<String>,
    pub task_id: Option<String>,
    pub dispatch_claim: Option<String>,
    pub launch_revision: Option<String>,
}

pub struct CommitSource<'a> {
    pub policy_bytes: Option<&'a [u8]>,
    pub policy_source: Option<&'a str>,
    pub expect_dispatch: Option<&'a str>,
}

pub struct Store {
    root: PathBuf,
}

struct Lock {
    _file: File,
}

impl Store {
    pub fn new(root: impl AsRef<Path>) -> Result<Self, String> {
        let root = root.as_ref().to_path_buf();
        if root.as_os_str().is_empty() {
            return Err("coordination directory is empty".into());
        }
        if let Ok(metadata) = fs::symlink_metadata(&root)
            && metadata.file_type().is_symlink()
        {
            return Err("coordination directory must not be a symlink".into());
        }
        DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(root.join("reservations"))
            .map_err(|e| format!("cannot create coordination directory: {e}"))?;
        validate_private_dir(&root, "coordination directory")?;
        validate_private_dir(&root.join("reservations"), "reservations directory")?;
        Ok(Store { root })
    }

    /// Open coordination state for read-only inspection. Nothing is created:
    /// an absent coordination directory or reservations child is simply empty.
    pub fn open_read_only(root: impl AsRef<Path>) -> Result<Self, String> {
        let root = root.as_ref().to_path_buf();
        if root.as_os_str().is_empty() {
            return Err("coordination directory is empty".into());
        }
        match fs::symlink_metadata(&root) {
            Ok(metadata) => {
                if metadata.file_type().is_symlink() {
                    return Err("coordination directory must not be a symlink".into());
                }
                validate_private_dir(&root, "coordination directory")?;
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(format!("cannot inspect coordination directory: {error}")),
        }
        Ok(Store { root })
    }

    /// Validate existing admission state without creating directories or files.
    /// A present lock remains held for the whole read-only inspection.
    pub fn check(root: impl AsRef<Path>) -> Result<(), String> {
        let root = root.as_ref().to_path_buf();
        if root.as_os_str().is_empty() {
            return Err("coordination directory is empty".into());
        }
        let metadata = fs::symlink_metadata(&root)
            .map_err(|e| format!("cannot inspect coordination directory: {e}"))?;
        if metadata.file_type().is_symlink() {
            return Err("coordination directory must not be a symlink".into());
        }
        validate_private_dir(&root, "coordination directory")?;
        let store = Store { root: root.clone() };
        let lock_path = root.join("lock");
        let _held_lock = match OpenOptions::new()
            .read(true)
            .write(true)
            .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY)
            .open(&lock_path)
        {
            Ok(file) => {
                validate_file_metadata(
                    &file.metadata().map_err(|e| e.to_string())?,
                    "reservation lock",
                )?;
                if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } != 0 {
                    let error = std::io::Error::last_os_error();
                    if error.raw_os_error() == Some(libc::EWOULDBLOCK) {
                        return Err("reservation lock is held".into());
                    }
                    return Err(format!("cannot inspect reservation lock: {error}"));
                }
                Some(file)
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => None,
            Err(error) => return Err(format!("cannot inspect reservation lock: {error}")),
        };
        let reservations = root.join("reservations");
        match fs::symlink_metadata(&reservations) {
            Ok(metadata) if metadata.file_type().is_symlink() => {
                Err("reservations directory must not be a symlink".into())
            }
            Ok(_) => {
                validate_private_dir(&reservations, "reservations directory")?;
                store.read_all_locked().map(|_| ())
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(error) => Err(format!("cannot inspect reservations directory: {error}")),
        }
    }

    fn lock(&self) -> Result<Lock, String> {
        let path = self.root.join("lock");
        let file = OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .mode(0o600)
            .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY)
            .open(&path)
            .map_err(|e| format!("cannot lock reservations: {e}"))?;
        validate_file_metadata(
            &file.metadata().map_err(|e| e.to_string())?,
            "reservation lock",
        )?;
        // flock is process-failure safe: process death closes the descriptor and
        // releases the lock, avoiding stale-lock deletion races entirely.
        if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX) } != 0 {
            return Err(format!(
                "cannot lock reservations: {}",
                std::io::Error::last_os_error()
            ));
        }
        Ok(Lock { _file: file })
    }

    pub fn reserve(&self, mut request: ReserveRequest) -> Result<Reservation, String> {
        let primary_pool_key = request.pool_key.clone();
        request.pool_keys.push(request.pool_key.clone());
        request.pool_keys.retain(|key| !key.is_empty());
        request.pool_keys.sort();
        request.pool_keys.dedup();
        request.pool_key = primary_pool_key;
        validate_identity(&request)?;
        if request.estimate.as_ref().is_some_and(|e| !e.valid()) {
            return Err("invalid reservation estimate".into());
        }
        require_limit_identity(
            &request.limits,
            &request.pool_keys,
            request.repository.as_deref(),
            request.checkout.as_deref(),
        )?;
        if let Some(checkout) = &request.checkout {
            let canonical = resolve_worktree_root(checkout)?;
            request.checkout = Some(canonical.to_string_lossy().into_owned());
        }
        let _lock = self.lock()?;
        let existing = self.read_all_locked()?;
        if existing.iter().any(|reservation| {
            live(reservation)
                && reservation.task_id == request.task_id
                && reservation.assignment_id == request.assignment_id
        }) {
            return Err("assignment-active".into());
        }
        if let Some(checkout) = &request.checkout
            && existing.iter().any(|reservation| {
                live(reservation) && reservation.checkout.as_ref() == Some(checkout)
            })
        {
            return Err("checkout-writer-active".into());
        }
        if let Some(limit) = request.template_limit {
            let held = existing
                .iter()
                .filter(|reservation| live(reservation) && reservation.template == request.template)
                .count() as u32;
            if held >= limit {
                return Err("template occupancy is full".into());
            }
        }
        request.limits = shared_configured_limits(
            &existing,
            None,
            &request.pool_keys,
            request.repository.as_deref(),
            request.checkout.as_deref(),
            request.limits,
        )?;
        check_limits(
            &existing,
            None,
            &request.pool_keys,
            request.repository.as_ref(),
            request.checkout.as_deref(),
            &request.limits,
        )?;
        let now = now();
        let seed = format!(
            "{}|{}|{}|{}|{}",
            request.task_id,
            request.assignment_id,
            now,
            std::process::id(),
            existing.len()
        );
        let reservation_id = format!("rsv_{}", digest::short(&digest::bytes(seed.as_bytes())));
        let reservation = Reservation {
            schema: "sum-route-reservation-v1".into(),
            reservation_id,
            task_id: request.task_id,
            assignment_id: request.assignment_id,
            role: request.role,
            template: request.template,
            pool_key: request.pool_key,
            pool_keys: request.pool_keys,
            policy_revision: request.policy_revision,
            template_revision: request.template_revision,
            state: ReservationState::Reserved,
            estimate: request.estimate,
            repository: request.repository,
            checkout: request.checkout,
            limits: request.limits,
            template_limit: request.template_limit,
            policy_governed: request.policy_governed,
            policy_source: request.policy_source,
            fixed_command: request.fixed_command,
            dispatch_claim: String::new(),
            created_at: now.clone(),
            updated_at: now,
        };
        let bytes = serde_json::to_vec_pretty(&reservation).expect("reservation serializes");
        if bytes.len() > MAX_RESERVATION_RECORD_BYTES {
            return Err("reservation-record-oversized".into());
        }
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    pub fn commit(
        &self,
        reservation_id: &str,
        policy_revision: &str,
        template_revision: &str,
        supplied_limits: &Limits,
        source: CommitSource<'_>,
    ) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        if let Some(expected) = source.expect_dispatch.filter(|value| !value.is_empty()) {
            if reservation.dispatch_claim.is_empty()
                || expected != reservation.dispatch_claim.as_str()
            {
                return Err("reservation-identity-mismatch".into());
            }
        } else if !reservation.dispatch_claim.is_empty() {
            return Err("reservation-identity-mismatch".into());
        }
        if reservation.policy_governed {
            let Some(bytes) = source.policy_bytes else {
                return Err("policy-source-required".into());
            };
            if crate::digest::bytes(bytes) != reservation.policy_revision {
                return Err("policy-revision-mismatch".into());
            }
            let Some(path) = source.policy_source else {
                return Err("policy-source-required".into());
            };
            if reservation.policy_source.is_empty() {
                return Err("policy-source-required".into());
            }
            same_policy_source(&reservation.policy_source, path)?;
            current_template_still_matches(bytes, &reservation)?;
        }
        if reservation.state.is_terminal() || reservation.state == ReservationState::Active {
            return Err("reservation-not-committable".into());
        }
        if reservation.policy_revision != policy_revision {
            return Err("policy-revision-changed".into());
        }
        if reservation.template_revision != template_revision {
            return Err("template-revision-changed".into());
        }
        require_limit_identity(
            &reservation.limits,
            &reservation_pool_keys(&reservation),
            reservation.repository.as_deref(),
            reservation.checkout.as_deref(),
        )?;
        for (supplied, persisted, name) in [
            (supplied_limits.total, reservation.limits.total, "total"),
            (
                supplied_limits.per_repository,
                reservation.limits.per_repository,
                "repository",
            ),
            (
                supplied_limits.per_pool,
                reservation.limits.per_pool,
                "pool",
            ),
            (
                supplied_limits.per_checkout,
                reservation.limits.per_checkout,
                "checkout",
            ),
        ] {
            if supplied.is_some() && supplied != persisted {
                return Err(format!("commit-{name}-limit-mismatch"));
            }
        }
        let existing = self.read_all_locked()?;
        if let Some(limit) = reservation.template_limit {
            let held = existing
                .iter()
                .filter(|other| {
                    other.reservation_id != reservation.reservation_id
                        && live(other)
                        && other.template == reservation.template
                })
                .count() as u32;
            if held >= limit {
                return Err("template occupancy is full".into());
            }
        }
        let effective = shared_configured_limits(
            &existing,
            Some(reservation_id),
            &reservation_pool_keys(&reservation),
            reservation.repository.as_deref(),
            reservation.checkout.as_deref(),
            reservation.limits.clone(),
        )?;
        check_limits(
            &existing,
            Some(reservation_id),
            &reservation_pool_keys(&reservation),
            reservation.repository.as_ref(),
            reservation.checkout.as_deref(),
            &effective,
        )?;
        reservation.state = ReservationState::Active;
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    /// Atomically release only the exact expected state. Releasing an active or
    /// uncertain reservation requires reconciliation first; comparison and write
    /// happen under the same admission lock. Terminal records remain immutable.
    pub fn release(
        &self,
        reservation_id: &str,
        expected_state: ReservationState,
    ) -> Result<Reservation, String> {
        self.release_with_identity(reservation_id, expected_state, &ReleaseIdentity::default())
    }

    /// Atomically release only the exact expected state and assignment identity.
    pub fn release_with_identity(
        &self,
        reservation_id: &str,
        expected_state: ReservationState,
        identity: &ReleaseIdentity,
    ) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        if identity
            .assignment_id
            .as_ref()
            .is_some_and(|expected| *expected != reservation.assignment_id)
            || identity
                .role
                .as_ref()
                .is_some_and(|expected| *expected != reservation.role)
            || identity
                .template
                .as_ref()
                .is_some_and(|expected| *expected != reservation.template)
            || identity
                .task_id
                .as_ref()
                .is_some_and(|expected| *expected != reservation.task_id)
        {
            return Err("reservation-identity-mismatch".into());
        }
        if reservation.state.is_terminal() {
            if reservation.state == expected_state {
                return Ok(reservation);
            }
            return Err("reservation-state-changed".into());
        }
        if reservation.state != expected_state {
            return Err("reservation-state-changed".into());
        }
        if matches!(
            reservation.state,
            ReservationState::Active | ReservationState::Uncertain
        ) {
            return Err("reservation-not-releasable".into());
        }
        reservation.state = ReservationState::Released;
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    /// Reconcile only on explicit evidence. No reservation ever expires merely
    /// because time elapsed; uncertain possibly-live work stays counted.
    pub fn reconcile(
        &self,
        reservation_id: &str,
        evidence: &str,
        policy_bytes: Option<&[u8]>,
        policy_source: Option<&str>,
        identity: Option<&ReleaseIdentity>,
    ) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        if !matches!(evidence, "live" | "settled" | "failed" | "uncertain") {
            return Err("unknown reconciliation evidence".into());
        }
        if reservation.state.is_terminal() {
            return Ok(reservation);
        }
        if evidence == "live" {
            if reservation.policy_governed {
                let Some(bytes) = policy_bytes else {
                    return Err("policy-source-required".into());
                };
                if crate::digest::bytes(bytes) != reservation.policy_revision {
                    return Err("policy-revision-mismatch".into());
                }
                let Some(path) = policy_source else {
                    return Err("policy-source-required".into());
                };
                if reservation.policy_source.is_empty() {
                    return Err("policy-source-required".into());
                }
                same_policy_source(&reservation.policy_source, path)?;
                current_template_still_matches(bytes, &reservation)?;
            }
            let existing = self.read_all_locked()?;
            if let Some(limit) = reservation.template_limit {
                let held = existing
                    .iter()
                    .filter(|other| {
                        other.reservation_id != reservation.reservation_id
                            && live(other)
                            && other.template == reservation.template
                    })
                    .count() as u32;
                if held >= limit {
                    return Err("template occupancy is full".into());
                }
            }
            require_limit_identity(
                &reservation.limits,
                &reservation_pool_keys(&reservation),
                reservation.repository.as_deref(),
                reservation.checkout.as_deref(),
            )?;
            let effective = shared_configured_limits(
                &existing,
                Some(reservation_id),
                &reservation_pool_keys(&reservation),
                reservation.repository.as_deref(),
                reservation.checkout.as_deref(),
                reservation.limits.clone(),
            )?;
            check_limits(
                &existing,
                Some(reservation_id),
                &reservation_pool_keys(&reservation),
                reservation.repository.as_ref(),
                reservation.checkout.as_deref(),
                &effective,
            )?;
        }
        if let Some(identity) = identity
            && (identity
                .assignment_id
                .as_ref()
                .is_some_and(|expected| expected != &reservation.assignment_id)
                || identity
                    .role
                    .as_ref()
                    .is_some_and(|expected| expected != &reservation.role)
                || identity
                    .template
                    .as_ref()
                    .is_some_and(|expected| expected != &reservation.template)
                || identity
                    .task_id
                    .as_ref()
                    .is_some_and(|expected| expected != &reservation.task_id))
        {
            return Err("reservation-identity-mismatch".into());
        }
        if evidence != "uncertain" {
            let claim = identity
                .and_then(|item| item.dispatch_claim.clone())
                .filter(|value| !value.is_empty());
            if !reservation.dispatch_claim.is_empty() {
                if claim.as_deref() != Some(reservation.dispatch_claim.as_str()) {
                    return Err("reservation-identity-mismatch".into());
                }
            } else if claim.is_some() {
                return Err("reservation-identity-mismatch".into());
            }
        }
        if evidence == "live" && reservation.policy_governed && !reservation.template.is_empty() {
            let revision = identity.and_then(|item| item.launch_revision.clone());
            if revision.as_deref() != Some(reservation.template_revision.as_str())
                || reservation.template_revision.is_empty()
            {
                return Err("template-revision-changed".into());
            }
        }
        if evidence == "uncertain" {
            let claim = identity
                .and_then(|item| item.dispatch_claim.clone())
                .filter(|value| !value.is_empty());
            if reservation.state == ReservationState::Uncertain {
                if claim.as_deref() == Some(reservation.dispatch_claim.as_str())
                    && !reservation.dispatch_claim.is_empty()
                {
                    return Ok(reservation);
                }
                return Err("reservation-not-releasable".into());
            }
            if reservation.state != ReservationState::Reserved {
                return Err("reservation-not-releasable".into());
            }
            let Some(claim) = claim else {
                return Err("reservation-not-releasable".into());
            };
            reservation.dispatch_claim = claim;
        }
        match evidence {
            "live" => reservation.state = ReservationState::Active,
            "settled" => reservation.state = ReservationState::Settled,
            "failed" => reservation.state = ReservationState::Failed,
            "uncertain" => reservation.state = ReservationState::Uncertain,
            _ => unreachable!("validated reconciliation evidence"),
        }
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    /// Validate that an active policy-governed receipt still qualifies under
    /// the current contents of its recorded policy source. This performs the
    /// same policy, template-revision, template-cap, and shared-cap checks as
    /// a live reconciliation, but never changes the receipt.
    pub fn qualify_active(
        &self,
        reservation_id: &str,
        policy_bytes: Option<&[u8]>,
        policy_source: Option<&str>,
        launch_revision: Option<&str>,
    ) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let reservation = self.read_locked(reservation_id)?;
        if reservation.state != ReservationState::Active {
            return Err("reservation-state-changed".into());
        }
        if !reservation.policy_governed {
            return Err("policy-source-required".into());
        }
        let Some(bytes) = policy_bytes else {
            return Err("policy-source-required".into());
        };
        if crate::digest::bytes(bytes) != reservation.policy_revision {
            return Err("policy-revision-mismatch".into());
        }
        let Some(path) = policy_source else {
            return Err("policy-source-required".into());
        };
        if reservation.policy_source.is_empty() {
            return Err("policy-source-required".into());
        }
        same_policy_source(&reservation.policy_source, path)?;
        current_template_still_matches(bytes, &reservation)?;
        if !reservation.template.is_empty()
            && (launch_revision != Some(reservation.template_revision.as_str())
                || reservation.template_revision.is_empty())
        {
            return Err("template-revision-changed".into());
        }
        let existing = self.read_all_locked()?;
        if let Some(limit) = reservation.template_limit {
            let held = existing
                .iter()
                .filter(|other| {
                    other.reservation_id != reservation.reservation_id
                        && live(other)
                        && other.template == reservation.template
                })
                .count() as u32;
            if held >= limit {
                return Err("template occupancy is full".into());
            }
        }
        require_limit_identity(
            &reservation.limits,
            &reservation_pool_keys(&reservation),
            reservation.repository.as_deref(),
            reservation.checkout.as_deref(),
        )?;
        let effective = shared_configured_limits(
            &existing,
            Some(reservation_id),
            &reservation_pool_keys(&reservation),
            reservation.repository.as_deref(),
            reservation.checkout.as_deref(),
            reservation.limits.clone(),
        )?;
        check_limits(
            &existing,
            Some(reservation_id),
            &reservation_pool_keys(&reservation),
            reservation.repository.as_ref(),
            reservation.checkout.as_deref(),
            &effective,
        )?;
        Ok(reservation)
    }

    pub fn reservations(&self) -> Result<Vec<Reservation>, String> {
        let _lock = self.lock()?;
        self.read_all_locked()
    }

    /// Read an existing initialized store without creating directories or taking the lock file.
    pub fn reservations_readonly(root: impl AsRef<Path>) -> Result<Vec<Reservation>, String> {
        let root = root.as_ref().to_path_buf();
        let metadata =
            fs::symlink_metadata(&root).map_err(|_| "coordination-store-missing".to_string())?;
        if metadata.file_type().is_symlink() {
            return Err("coordination directory must not be a symlink".into());
        }
        if !metadata.is_dir() {
            return Err("coordination-store-missing".into());
        }
        validate_private_dir(&root, "coordination directory")?;
        validate_private_dir(&root.join("reservations"), "reservations directory")?;
        let store = Store { root };
        store.read_all_locked()
    }

    fn lock_existing(&self) -> Result<Option<Lock>, String> {
        let path = self.root.join("lock");
        let file = match OpenOptions::new()
            .read(true)
            .write(true)
            .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_NOCTTY)
            .open(&path)
        {
            Ok(file) => file,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(error) => return Err(format!("cannot lock reservations: {error}")),
        };
        validate_file_metadata(
            &file.metadata().map_err(|e| e.to_string())?,
            "reservation lock",
        )?;
        if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX) } != 0 {
            return Err(format!(
                "cannot lock reservations: {}",
                std::io::Error::last_os_error()
            ));
        }
        Ok(Some(Lock { _file: file }))
    }

    /// Read reservations without creating the coordination directory,
    /// reservations child, or lock. Existing state is still validated and a
    /// present lock is held while records are read.
    pub fn reservations_read_only(&self) -> Result<Vec<Reservation>, String> {
        match fs::symlink_metadata(&self.root) {
            Ok(metadata) => {
                if metadata.file_type().is_symlink() {
                    return Err("coordination directory must not be a symlink".into());
                }
                validate_private_dir(&self.root, "coordination directory")?;
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(error) => return Err(format!("cannot inspect coordination directory: {error}")),
        }
        let _lock = self.lock_existing()?;
        let reservations = self.root.join("reservations");
        match fs::symlink_metadata(&reservations) {
            Ok(metadata) => {
                if metadata.file_type().is_symlink() {
                    return Err("reservations directory must not be a symlink".into());
                }
                validate_private_dir(&reservations, "reservations directory")?;
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(error) => return Err(format!("cannot inspect reservations directory: {error}")),
        }
        self.read_all_locked()
    }

    fn path(&self, id: &str) -> PathBuf {
        self.root.join("reservations").join(format!("{id}.json"))
    }

    fn read_locked(&self, id: &str) -> Result<Reservation, String> {
        if !valid_id(id) {
            return Err("invalid reservation id".into());
        }
        let bytes = read_validated_file(&self.path(id), "reservation")
            .map_err(|_| "reservation-missing".to_string())?;
        let reservation: Reservation =
            serde_json::from_slice(&bytes).map_err(|_| "reservation-malformed".to_string())?;
        validate_reservation_record(&reservation)?;
        if reservation.reservation_id != id {
            return Err("reservation-malformed".into());
        }
        Ok(reservation)
    }

    fn read_all_locked(&self) -> Result<Vec<Reservation>, String> {
        let mut result = Vec::new();
        let entries = fs::read_dir(self.root.join("reservations"))
            .map_err(|e| format!("cannot read reservations: {e}"))?;
        for entry in entries {
            let entry = entry.map_err(|e| format!("cannot read reservations: {e}"))?;
            let path = entry.path();
            if path.extension().and_then(|x| x.to_str()) != Some("json") {
                continue;
            }
            let bytes = read_validated_file(&path, "reservation")
                .map_err(|e| format!("cannot read reservation: {e}"))?;
            let reservation: Reservation = serde_json::from_slice(&bytes)
                .map_err(|_| "reservation-store-malformed".to_string())?;
            validate_reservation_record(&reservation)?;
            if path.file_stem().and_then(|x| x.to_str())
                != Some(reservation.reservation_id.as_str())
            {
                return Err("reservation-store-malformed".into());
            }
            result.push(reservation);
        }
        result.sort_by(|a, b| a.reservation_id.cmp(&b.reservation_id));
        Ok(result)
    }

    fn write_atomic_locked(&self, reservation: &Reservation) -> Result<(), String> {
        if !valid_id(&reservation.reservation_id) {
            return Err("invalid reservation id".into());
        }
        let bytes = serde_json::to_vec_pretty(reservation).expect("reservation serializes");
        let unique = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos();
        let temporary = self.root.join("reservations").join(format!(
            ".{}.{}.{}.tmp",
            reservation.reservation_id,
            std::process::id(),
            unique
        ));
        let mut temporary_guard = TemporaryPath::armed(temporary.clone());
        {
            let mut file = OpenOptions::new()
                .write(true)
                .create_new(true)
                .mode(0o600)
                .custom_flags(libc::O_NOFOLLOW)
                .open(&temporary)
                .map_err(|e| format!("cannot stage reservation: {e}"))?;
            file.write_all(&bytes)
                .and_then(|_| file.sync_all())
                .map_err(|e| format!("cannot write reservation: {e}"))?;
        }
        fs::rename(&temporary, self.path(&reservation.reservation_id)).map_err(|e| {
            format!("reservation-durability-uncertain-reconcile-required: cannot commit reservation write: {e}")
        })?;
        temporary_guard.disarm();
        let directory = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC)
            .open(self.root.join("reservations"))
            .map_err(|e| format!("reservation-durability-uncertain-reconcile-required: {e}"))?;
        validate_dir_metadata(
            &directory
                .metadata()
                .map_err(|e| format!("reservation-durability-uncertain-reconcile-required: {e}"))?,
            "reservations directory",
        )
        .map_err(|e| format!("reservation-durability-uncertain-reconcile-required: {e}"))?;
        directory
            .sync_all()
            .map_err(|e| format!("reservation-durability-uncertain-reconcile-required: {e}"))?;
        read_validated_file(&self.path(&reservation.reservation_id), "reservation")
            .map_err(|e| format!("reservation-durability-uncertain-reconcile-required: {e}"))?;
        Ok(())
    }
}

fn same_policy_source(saved: &str, supplied: &str) -> Result<(), String> {
    if saved.is_empty() {
        return Err("policy-source-required".into());
    }
    let supplied_path =
        std::fs::canonicalize(supplied).map_err(|_| "policy-source-required".to_string())?;
    if saved != supplied_path.to_string_lossy() {
        return Err("policy-source-mismatch".into());
    }
    Ok(())
}

fn current_template_still_matches(bytes: &[u8], reservation: &Reservation) -> Result<(), String> {
    if reservation.template.is_empty() {
        return Ok(());
    }
    let document = crate::policy::Policy::parse(bytes)?;
    let Some(candidate) = document.templates.get(&reservation.template) else {
        return Err("template-revision-changed".into());
    };
    if reservation.template_limit.is_some()
        && candidate.max_concurrent != reservation.template_limit
    {
        return Err("template-limit-mismatch".into());
    }
    Ok(())
}

fn reservation_pool_keys(reservation: &Reservation) -> Vec<String> {
    let mut keys = reservation.pool_keys.clone();
    if keys.is_empty() && !reservation.pool_key.is_empty() {
        keys.push(reservation.pool_key.clone());
    }
    keys.sort();
    keys.dedup();
    keys
}

fn merge_limit(current: Option<u32>, peer: Option<u32>) -> Result<Option<u32>, String> {
    match (current, peer) {
        (Some(left), Some(right)) if left != right => Err("configured-limit-mismatch".into()),
        (None, Some(peer)) => Ok(Some(peer)),
        (current, _) => Ok(current),
    }
}

fn shared_configured_limits(
    existing: &[Reservation],
    exclude_id: Option<&str>,
    pool_keys: &[String],
    repository: Option<&str>,
    checkout: Option<&str>,
    mut limits: Limits,
) -> Result<Limits, String> {
    for peer in existing.iter().filter(|reservation| {
        !reservation.state.is_terminal() && Some(reservation.reservation_id.as_str()) != exclude_id
    }) {
        limits.total = merge_limit(limits.total, peer.limits.total)?;
        if repository.is_some() && peer.repository.as_deref() == repository {
            limits.per_repository = merge_limit(limits.per_repository, peer.limits.per_repository)?;
        }
        if checkout.is_some() && peer.checkout.as_deref() == checkout {
            limits.per_checkout = merge_limit(limits.per_checkout, peer.limits.per_checkout)?;
        }
        let peer_keys = reservation_pool_keys(peer);
        let same_keys = !pool_keys.is_empty()
            && pool_keys
                .iter()
                .all(|key| !key.is_empty() && peer_keys.iter().any(|peer_key| peer_key == key));
        if same_keys {
            limits.per_pool = merge_limit(limits.per_pool, peer.limits.per_pool)?;
        }
    }
    Ok(limits)
}

fn require_limit_identity(
    limits: &Limits,
    pool_keys: &[String],
    repository: Option<&str>,
    checkout: Option<&str>,
) -> Result<(), String> {
    if limits.per_pool.is_some() && pool_keys.iter().all(|key| key.is_empty()) {
        return Err("pool-key-required".into());
    }
    if limits.per_repository.is_some() && repository.is_none_or(|value| value.is_empty()) {
        return Err("repository-identity-required".into());
    }
    if limits.per_checkout.is_some() && checkout.is_none_or(|value| value.is_empty()) {
        return Err("checkout-identity-required".into());
    }
    Ok(())
}

fn check_limits(
    existing: &[Reservation],
    exclude_id: Option<&str>,
    pool_keys: &[String],
    repository: Option<&String>,
    checkout: Option<&str>,
    limits: &Limits,
) -> Result<(), String> {
    let live: Vec<_> = existing
        .iter()
        .filter(|reservation| {
            live(reservation) && Some(reservation.reservation_id.as_str()) != exclude_id
        })
        .collect();
    if limits.total.is_some_and(|limit| live.len() as u32 >= limit) {
        return Err("total-limit-full".into());
    }
    if let (Some(limit), Some(repository)) = (limits.per_repository, repository)
        && live
            .iter()
            .filter(|r| r.repository.as_ref() == Some(repository))
            .count() as u32
            >= limit
    {
        return Err("repository-limit-full".into());
    }
    for key in pool_keys.iter().filter(|key| !key.is_empty()) {
        let mut cap = limits.per_pool;
        for peer in existing.iter().filter(|reservation| {
            !reservation.state.is_terminal()
                && Some(reservation.reservation_id.as_str()) != exclude_id
                && reservation_pool_keys(reservation)
                    .iter()
                    .any(|peer_key| peer_key == key)
        }) {
            cap = merge_limit(cap, peer.limits.per_pool)?;
        }
        if let Some(limit) = cap {
            let held = live
                .iter()
                .filter(|reservation| reservation_pool_keys(reservation).contains(key))
                .count() as u32;
            if held >= limit {
                return Err("pool-limit-full".into());
            }
        }
    }
    if let (Some(limit), Some(checkout)) = (limits.per_checkout, checkout)
        && live
            .iter()
            .filter(|r| r.checkout.as_deref() == Some(checkout))
            .count() as u32
            >= limit
    {
        return Err("checkout-limit-full".into());
    }
    if let Some(checkout) = checkout
        && live.iter().any(|r| r.checkout.as_deref() == Some(checkout))
    {
        return Err("checkout-writer-active".into());
    }
    Ok(())
}

fn live(reservation: &Reservation) -> bool {
    !reservation.state.is_terminal()
}

fn is_false(value: &bool) -> bool {
    !*value
}

fn valid_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= 128
        && id
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
}

fn valid_identity(value: &str) -> bool {
    !value.trim().is_empty() && value.len() <= 512 && !value.chars().any(char::is_control)
}

fn valid_persisted_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 512
}

fn validate_identity(request: &ReserveRequest) -> Result<(), String> {
    for value in [&request.task_id, &request.assignment_id, &request.role] {
        if !valid_identity(value) {
            return Err("invalid reservation identity".into());
        }
    }
    if request.fixed_command {
        if !request.template.is_empty() {
            return Err("invalid reservation identity".into());
        }
    } else if !valid_identity(&request.template) {
        return Err("invalid reservation identity".into());
    }
    for value in [&request.policy_revision, &request.template_revision] {
        if value.is_empty() || value.len() > 512 || value.chars().any(char::is_control) {
            return Err("invalid reservation identity".into());
        }
    }
    if request
        .pool_keys
        .iter()
        .any(|key| key.is_empty() || key.len() > 512 || key.chars().any(char::is_control))
    {
        return Err("invalid reservation identity".into());
    }
    for value in [&request.repository, &request.checkout]
        .into_iter()
        .flatten()
    {
        if value.len() > 4096 || value.chars().any(char::is_control) {
            return Err("invalid reservation identity".into());
        }
    }
    Ok(())
}

fn validate_reservation_record(reservation: &Reservation) -> Result<(), String> {
    if reservation.schema != "sum-route-reservation-v1"
        || !valid_id(&reservation.reservation_id)
        || !valid_persisted_identity(&reservation.task_id)
        || !valid_persisted_identity(&reservation.assignment_id)
        || !valid_persisted_identity(&reservation.role)
        || (!reservation.fixed_command && !valid_persisted_identity(&reservation.template))
        || (reservation.fixed_command && !reservation.template.is_empty())
        || reservation.pool_key.len() > 512
        || reservation
            .pool_keys
            .iter()
            .any(|key| !valid_persisted_identity(key))
        || reservation.estimate.as_ref().is_some_and(|e| !e.valid())
    {
        return Err("reservation-malformed".into());
    }
    Ok(())
}

fn validate_private_dir(path: &Path, what: &str) -> Result<(), String> {
    let file = OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC)
        .open(path)
        .map_err(|e| format!("cannot inspect {what}: {e}"))?;
    validate_dir_metadata(&file.metadata().map_err(|e| e.to_string())?, what)
}

fn validate_dir_metadata(metadata: &fs::Metadata, what: &str) -> Result<(), String> {
    if !metadata.is_dir() {
        return Err(format!("{what} must be a real directory"));
    }
    validate_owner_mode(metadata, what, 0o700)
}

fn validate_file_metadata(metadata: &fs::Metadata, what: &str) -> Result<(), String> {
    if !metadata.is_file() {
        return Err(format!("{what} must be a regular file"));
    }
    validate_owner_mode(metadata, what, 0o600)?;
    if metadata.nlink() != 1 && what == "reservation lock" {
        return Err("reservation lock is linked".into());
    }
    Ok(())
}

fn validate_owner_mode(metadata: &fs::Metadata, what: &str, mode: u32) -> Result<(), String> {
    if metadata.uid() != unsafe { libc::geteuid() } {
        return Err(format!("{what} has the wrong owner"));
    }
    if metadata.permissions().mode() & 0o777 != mode {
        return Err(format!("{what} permissions are unsafe"));
    }
    Ok(())
}

fn read_validated_file(path: &Path, what: &str) -> Result<Vec<u8>, String> {
    let mut file = OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(path)
        .map_err(|e| format!("cannot read {what}: {e}"))?;
    validate_file_metadata(&file.metadata().map_err(|e| e.to_string())?, what)?;
    let mut bytes = Vec::new();
    std::io::Read::read_to_end(&mut file, &mut bytes)
        .map_err(|e| format!("cannot read {what}: {e}"))?;
    Ok(bytes)
}

fn resolve_worktree_root(checkout: &str) -> Result<PathBuf, String> {
    use std::io::Read;
    use std::process::Stdio;
    use std::time::{Duration, Instant};

    let canonical =
        fs::canonicalize(checkout).map_err(|_| "checkout-canonicalization-failed".to_string())?;
    if !canonical.is_dir() {
        return Err("checkout-canonicalization-failed".into());
    }
    let mut command = std::process::Command::new("git");
    command
        .arg("-C")
        .arg(&canonical)
        .args(["rev-parse", "--show-toplevel"])
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null());
    for key in [
        "GIT_DIR",
        "GIT_WORK_TREE",
        "GIT_CEILING_DIRECTORIES",
        "GIT_DISCOVERY_ACROSS_FILESYSTEM",
        "GIT_COMMON_DIR",
        "GIT_INDEX_FILE",
        "GIT_OBJECT_DIRECTORY",
        "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    ] {
        command.env_remove(key);
    }
    let mut child = command
        .spawn()
        .map_err(|_| "checkout-worktree-unresolvable".to_string())?;
    let mut stdout = child.stdout.take().expect("piped stdout").take(4097);
    let (send, recv) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let mut bytes = Vec::new();
        let _ = stdout.read_to_end(&mut bytes);
        let _ = send.send(bytes);
    });
    let start = Instant::now();
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break Some(status),
            Ok(None) if start.elapsed() < Duration::from_secs(2) => {
                std::thread::sleep(Duration::from_millis(10))
            }
            Ok(None) => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
            Err(_) => break None,
        }
    };
    if !status.is_some_and(|status| status.success()) {
        return Err("checkout-worktree-unresolvable".into());
    }
    let bytes = recv
        .recv_timeout(Duration::from_millis(100))
        .map_err(|_| "checkout-worktree-unresolvable".to_string())?;
    if bytes.len() > 4096 {
        return Err("checkout-worktree-unresolvable".into());
    }
    let text =
        String::from_utf8(bytes).map_err(|_| "checkout-worktree-unresolvable".to_string())?;
    let root = text
        .strip_suffix("\r\n")
        .or_else(|| text.strip_suffix('\n'))
        .unwrap_or(&text);
    if root.is_empty() || root.contains('\0') || root.contains('\n') || root.contains('\r') {
        return Err("checkout-worktree-unresolvable".into());
    }
    let root = fs::canonicalize(root).map_err(|_| "checkout-worktree-unresolvable".to_string())?;
    if !canonical.starts_with(&root) {
        return Err("checkout-worktree-unresolvable".into());
    }
    Ok(root)
}

struct TemporaryPath {
    path: PathBuf,
    armed: bool,
}

impl TemporaryPath {
    fn armed(path: PathBuf) -> Self {
        Self { path, armed: true }
    }

    fn disarm(&mut self) {
        self.armed = false;
    }
}

impl Drop for TemporaryPath {
    fn drop(&mut self) {
        if self.armed {
            let _ = fs::remove_file(&self.path);
        }
    }
}

fn now() -> String {
    let seconds = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    remainder::format_time(seconds)
}
