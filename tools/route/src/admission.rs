//! Minimum atomic local admission reservations for concurrent automatic launches.
//!
//! This is local workspace/core coordination only. It is not distributed
//! cross-machine locking and cannot enforce a provider-side global cap.

use std::fs::{self, OpenOptions};
use std::io::Write;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use crate::digest;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum ReservationState {
    Reserved,
    Active,
    Uncertain,
    Released,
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
    pub pool_key: String,
    pub policy_revision: String,
    pub template_revision: String,
    pub state: ReservationState,
    #[serde(default)]
    pub estimate: Option<Estimate>,
    #[serde(default)]
    pub repository: Option<String>,
    #[serde(default)]
    pub checkout: Option<String>,
    pub created_at: String,
    pub updated_at: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Estimate {
    pub amount: f64,
    pub unit: String,
}

#[derive(Debug, Clone, Default)]
pub struct Limits {
    pub total: Option<u32>,
    pub per_repository: Option<u32>,
    pub per_pool: Option<u32>,
}

#[derive(Debug, Clone)]
pub struct ReserveRequest {
    pub task_id: String,
    pub assignment_id: String,
    pub role: String,
    pub template: String,
    pub pool_key: String,
    pub policy_revision: String,
    pub template_revision: String,
    pub estimate: Option<Estimate>,
    pub repository: Option<String>,
    pub checkout: Option<String>,
    pub limits: Limits,
}

pub struct Store {
    root: PathBuf,
}

struct Lock {
    path: PathBuf,
}

impl Drop for Lock {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.path);
    }
}

impl Store {
    pub fn new(root: impl AsRef<Path>) -> Result<Self, String> {
        let root = root.as_ref().to_path_buf();
        let existed = root.exists();
        fs::create_dir_all(root.join("reservations"))
            .map_err(|e| format!("cannot create coordination directory: {e}"))?;
        if !existed {
            fs::set_permissions(&root, fs::Permissions::from_mode(0o700))
                .map_err(|e| format!("cannot protect coordination directory: {e}"))?;
        }
        let metadata = fs::metadata(&root)
            .map_err(|e| format!("cannot inspect coordination directory: {e}"))?;
        if metadata.permissions().mode() & 0o077 != 0 {
            return Err("coordination directory must be private (mode 0700)".into());
        }
        Ok(Store { root })
    }

    fn lock(&self) -> Result<Lock, String> {
        let path = self.root.join("lock");
        for _ in 0..100 {
            match OpenOptions::new().write(true).create_new(true).open(&path) {
                Ok(mut file) => {
                    let _ = writeln!(file, "{}", std::process::id());
                    return Ok(Lock { path });
                }
                Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => {
                    if stale_lock(&path) {
                        let _ = fs::remove_file(&path);
                        continue;
                    }
                    std::thread::sleep(std::time::Duration::from_millis(5));
                }
                Err(err) => return Err(format!("cannot lock reservations: {err}")),
            }
        }
        Err("reservation store is locked".into())
    }

    pub fn reserve(&self, request: ReserveRequest) -> Result<Reservation, String> {
        validate_identity(&request)?;
        let _lock = self.lock()?;
        let existing = self.read_all_locked()?;
        if let Some(checkout) = &request.checkout
            && existing.iter().any(|reservation| {
                live(reservation) && reservation.checkout.as_ref() == Some(checkout)
            })
        {
            return Err("checkout-writer-active".into());
        }
        let count = |predicate: &dyn Fn(&Reservation) -> bool| {
            existing.iter().filter(|r| live(r) && predicate(r)).count() as u32
        };
        if request
            .limits
            .total
            .is_some_and(|limit| count(&|_| true) >= limit)
        {
            return Err("total-limit-full".into());
        }
        if let (Some(limit), Some(repository)) =
            (request.limits.per_repository, &request.repository)
            && count(&|r| r.repository.as_ref() == Some(repository)) >= limit
        {
            return Err("repository-limit-full".into());
        }
        if request
            .limits
            .per_pool
            .is_some_and(|limit| count(&|r| r.pool_key == request.pool_key) >= limit)
        {
            return Err("pool-limit-full".into());
        }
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
            policy_revision: request.policy_revision,
            template_revision: request.template_revision,
            state: ReservationState::Reserved,
            estimate: request.estimate,
            repository: request.repository,
            checkout: request.checkout,
            created_at: now.clone(),
            updated_at: now,
        };
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    pub fn commit(
        &self,
        reservation_id: &str,
        policy_revision: &str,
        template_revision: &str,
        limits: &Limits,
    ) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        if reservation.state != ReservationState::Reserved
            && reservation.state != ReservationState::Uncertain
        {
            return Err("reservation-not-committable".into());
        }
        if reservation.policy_revision != policy_revision {
            return Err("policy-revision-changed".into());
        }
        if reservation.template_revision != template_revision {
            return Err("template-revision-changed".into());
        }
        let existing = self.read_all_locked()?;
        let others: Vec<_> = existing
            .iter()
            .filter(|other| other.reservation_id != reservation_id && live(other))
            .collect();
        if limits
            .total
            .is_some_and(|limit| others.len() as u32 >= limit)
        {
            return Err("total-limit-full".into());
        }
        if let (Some(limit), Some(repository)) = (limits.per_repository, &reservation.repository)
            && others
                .iter()
                .filter(|r| r.repository.as_ref() == Some(repository))
                .count() as u32
                >= limit
        {
            return Err("repository-limit-full".into());
        }
        if limits.per_pool.is_some_and(|limit| {
            others
                .iter()
                .filter(|r| r.pool_key == reservation.pool_key)
                .count() as u32
                >= limit
        }) {
            return Err("pool-limit-full".into());
        }
        if let Some(checkout) = &reservation.checkout
            && others
                .iter()
                .any(|other| other.checkout.as_ref() == Some(checkout))
        {
            return Err("checkout-writer-active".into());
        }
        reservation.state = ReservationState::Active;
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    pub fn release(&self, reservation_id: &str) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        reservation.state = ReservationState::Released;
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    /// Reconcile only on explicit evidence. No reservation ever expires merely
    /// because time elapsed; uncertain possibly-live work stays counted.
    pub fn reconcile(&self, reservation_id: &str, evidence: &str) -> Result<Reservation, String> {
        let _lock = self.lock()?;
        let mut reservation = self.read_locked(reservation_id)?;
        match evidence {
            "live" => {
                if reservation.state != ReservationState::Released {
                    reservation.state = ReservationState::Active;
                }
            }
            "settled" | "failed" => reservation.state = ReservationState::Released,
            "uncertain" => {
                if reservation.state != ReservationState::Released {
                    reservation.state = ReservationState::Uncertain;
                }
            }
            _ => return Err("unknown reconciliation evidence".into()),
        }
        reservation.updated_at = now();
        self.write_atomic_locked(&reservation)?;
        Ok(reservation)
    }

    pub fn reservations(&self) -> Result<Vec<Reservation>, String> {
        let _lock = self.lock()?;
        self.read_all_locked()
    }

    fn path(&self, id: &str) -> PathBuf {
        self.root.join("reservations").join(format!("{id}.json"))
    }

    fn read_locked(&self, id: &str) -> Result<Reservation, String> {
        if !id
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
        {
            return Err("invalid reservation id".into());
        }
        let bytes = fs::read(self.path(id)).map_err(|_| "reservation-missing".to_string())?;
        serde_json::from_slice(&bytes).map_err(|_| "reservation-malformed".to_string())
    }

    fn read_all_locked(&self) -> Result<Vec<Reservation>, String> {
        let mut result = Vec::new();
        let entries = fs::read_dir(self.root.join("reservations"))
            .map_err(|e| format!("cannot read reservations: {e}"))?;
        for entry in entries {
            let entry = entry.map_err(|e| format!("cannot read reservations: {e}"))?;
            if entry.path().extension().and_then(|x| x.to_str()) != Some("json") {
                continue;
            }
            let bytes =
                fs::read(entry.path()).map_err(|e| format!("cannot read reservation: {e}"))?;
            let reservation: Reservation = serde_json::from_slice(&bytes)
                .map_err(|_| "reservation-store-malformed".to_string())?;
            result.push(reservation);
        }
        result.sort_by(|a, b| a.reservation_id.cmp(&b.reservation_id));
        Ok(result)
    }

    fn write_atomic_locked(&self, reservation: &Reservation) -> Result<(), String> {
        let bytes = serde_json::to_vec_pretty(reservation).expect("reservation serializes");
        let temporary = self.root.join("reservations").join(format!(
            ".{}.{}.tmp",
            reservation.reservation_id,
            std::process::id()
        ));
        {
            let mut file = OpenOptions::new()
                .write(true)
                .create_new(true)
                .open(&temporary)
                .map_err(|e| format!("cannot stage reservation: {e}"))?;
            file.set_permissions(fs::Permissions::from_mode(0o600))
                .map_err(|e| format!("cannot protect reservation: {e}"))?;
            file.write_all(&bytes)
                .and_then(|_| file.sync_all())
                .map_err(|e| format!("cannot write reservation: {e}"))?;
        }
        fs::rename(&temporary, self.path(&reservation.reservation_id))
            .map_err(|e| format!("cannot commit reservation write: {e}"))?;
        let metadata = fs::metadata(self.path(&reservation.reservation_id))
            .map_err(|e| format!("cannot inspect reservation: {e}"))?;
        if metadata.permissions().mode() & 0o077 != 0 {
            return Err("reservation file permissions are unsafe".into());
        }
        Ok(())
    }
}

fn live(reservation: &Reservation) -> bool {
    matches!(
        reservation.state,
        ReservationState::Reserved | ReservationState::Active | ReservationState::Uncertain
    )
}

fn validate_identity(request: &ReserveRequest) -> Result<(), String> {
    for value in [
        &request.task_id,
        &request.assignment_id,
        &request.role,
        &request.template,
        &request.pool_key,
        &request.policy_revision,
        &request.template_revision,
    ] {
        if value.is_empty() || value.len() > 512 || value.chars().any(char::is_control) {
            return Err("invalid reservation identity".into());
        }
    }
    Ok(())
}

fn stale_lock(path: &Path) -> bool {
    let Ok(text) = fs::read_to_string(path) else {
        return false;
    };
    let Ok(pid) = text.trim().parse::<i32>() else {
        return false;
    };
    if pid == std::process::id() as i32 {
        return false;
    }
    // ponytail: process-existence probing is POSIX-local and enough for this local
    // workspace lock; a future cross-machine store needs real distributed locking.
    unsafe { libc::kill(pid, 0) != 0 }
}

fn now() -> String {
    let seconds = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    let days = seconds.div_euclid(86_400);
    let day_seconds = seconds.rem_euclid(86_400);
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let year = yoe + era * 400 + if (5 * doe + 2) / 153 + 3 <= 2 { 1 } else { 0 };
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let month = mp + if mp < 10 { 3 } else { -9 };
    let day = doy - (153 * mp + 2) / 5 + 1;
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}Z",
        day_seconds / 3600,
        day_seconds % 3600 / 60,
        day_seconds % 60
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicUsize, Ordering};

    static NEXT: AtomicUsize = AtomicUsize::new(0);

    fn store() -> (PathBuf, Store) {
        let root = std::env::temp_dir().join(format!(
            "sum-route-admission-{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        fs::create_dir_all(&root).unwrap();
        fs::set_permissions(&root, fs::Permissions::from_mode(0o700)).unwrap();
        let store = Store::new(&root).unwrap();
        (root, store)
    }

    fn request(id: &str, pool: &str) -> ReserveRequest {
        ReserveRequest {
            task_id: format!("task-{id}"),
            assignment_id: format!("assignment-{id}"),
            role: "build".into(),
            template: "template".into(),
            pool_key: pool.into(),
            policy_revision: "policy".into(),
            template_revision: "template".into(),
            estimate: Some(Estimate {
                amount: 1.0,
                unit: "percent".into(),
            }),
            repository: Some("owner/repo".into()),
            checkout: Some(format!("/checkout/{id}")),
            limits: Limits {
                total: Some(2),
                per_repository: Some(1),
                per_pool: Some(1),
            },
        }
    }

    #[test]
    fn limits_one_writer_commit_release_and_uncertain_reconciliation_work() {
        let (root, store) = store();
        let first = store.reserve(request("a", "pool")).unwrap();
        assert_eq!(first.state, ReservationState::Reserved);
        let mut second = request("b", "pool");
        second.repository = Some("owner/other".into());
        let err = store.reserve(second).unwrap_err();
        assert_eq!(err, "pool-limit-full");
        let committed = store
            .commit(
                &first.reservation_id,
                "policy",
                "template",
                &Limits::default(),
            )
            .unwrap();
        assert_eq!(committed.state, ReservationState::Active);
        assert!(
            store
                .commit(
                    &first.reservation_id,
                    "changed",
                    "template",
                    &Limits::default()
                )
                .is_err()
        );
        let uncertain = store.reconcile(&first.reservation_id, "uncertain").unwrap();
        assert_eq!(uncertain.state, ReservationState::Uncertain);
        assert!(
            store.reserve(request("c", "other")).is_err(),
            "uncertain still counts"
        );
        let released = store.reconcile(&first.reservation_id, "settled").unwrap();
        assert_eq!(released.state, ReservationState::Released);
        assert_eq!(store.reservations().unwrap().len(), 1);
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn concurrent_reserves_do_not_exceed_pool_limit() {
        let (root, store) = store();
        let root = std::sync::Arc::new(root);
        let mut handles = Vec::new();
        for index in 0..8 {
            let root = root.clone();
            handles.push(std::thread::spawn(move || {
                let store = Store::new(&*root).unwrap();
                let mut req = request(&index.to_string(), "pool");
                req.checkout = Some(format!("/checkout/{index}"));
                req.limits = Limits {
                    total: None,
                    per_repository: None,
                    per_pool: Some(2),
                };
                store.reserve(req).is_ok()
            }));
        }
        let successes = handles
            .into_iter()
            .map(|handle| handle.join().unwrap())
            .filter(|ok| *ok)
            .count();
        assert_eq!(successes, 2);
        assert_eq!(store.reservations().unwrap().len(), 2);
        let _ = fs::remove_dir_all(&*root);
    }
}
