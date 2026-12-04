//! Side-effect-free CLI/output compatibility metadata.

use serde::Serialize;

use crate::recovery::{
    INPUT_SCHEMA as RECOVERY_INPUT_SCHEMA, OUTPUT_SCHEMA as RECOVERY_OUTPUT_SCHEMA,
};
use crate::select::DECISION_SCHEMA;

pub const CONTRACT_SCHEMA: &str = "sum-route-contract-v1";
pub const CLI_CONTRACT_VERSION: u32 = 1;
pub const OUTPUT_SCHEMA_VERSION: u32 = 1;
pub const RESERVATION_SCHEMA: &str = "sum-route-reservation-v1";
pub const SOURCE_DIGEST_ALGORITHM: &str = "sha256-length-prefixed-source-v1";

#[derive(Debug, Serialize)]
pub struct Contract {
    pub schema: &'static str,
    pub package: &'static str,
    pub package_version: &'static str,
    pub cli_contract_version: u32,
    pub output_schema_version: u32,
    pub decision_schema: &'static str,
    pub reservation_schema: &'static str,
    pub recovery_input_schema: &'static str,
    pub recovery_output_schema: &'static str,
    pub source_digest_algorithm: &'static str,
    pub source_digest: &'static str,
}

pub fn current() -> Contract {
    Contract {
        schema: CONTRACT_SCHEMA,
        package: "sum-route",
        package_version: env!("CARGO_PKG_VERSION"),
        cli_contract_version: CLI_CONTRACT_VERSION,
        output_schema_version: OUTPUT_SCHEMA_VERSION,
        decision_schema: DECISION_SCHEMA,
        reservation_schema: RESERVATION_SCHEMA,
        recovery_input_schema: RECOVERY_INPUT_SCHEMA,
        recovery_output_schema: RECOVERY_OUTPUT_SCHEMA,
        source_digest_algorithm: SOURCE_DIGEST_ALGORITHM,
        source_digest: env!("SUM_ROUTE_SOURCE_DIGEST"),
    }
}
