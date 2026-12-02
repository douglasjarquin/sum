//! Non-secret content digests used to bind a selection to the inputs it inspected.

use sha2::{Digest, Sha256};

pub fn bytes(data: &[u8]) -> String {
    format!("sha256:{:x}", Sha256::digest(data))
}

/// Appends a variable-length slice with its fixed-width length, so concatenated
/// fields cannot be repartitioned into a different field sequence.
pub fn append_length_prefixed(out: &mut Vec<u8>, bytes: &[u8]) {
    let len = u64::try_from(bytes.len()).expect("frame length exceeds u64");
    out.extend_from_slice(&len.to_be_bytes());
    out.extend_from_slice(bytes);
}

/// First 12 characters, for observation references in human-facing output.
pub fn short(digest: &str) -> String {
    let hex = digest.strip_prefix("sha256:").unwrap_or(digest);
    hex.chars().take(12).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn short_truncates_on_character_boundaries() {
        assert_eq!(short("sha256:0123456789abcdef"), "0123456789ab");
        assert_eq!(short("12345678901éx"), "12345678901é");
        assert_eq!(short("éééééééééééééé"), "é".repeat(12));
    }
}
