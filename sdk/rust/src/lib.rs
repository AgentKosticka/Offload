//! Build a WASI command with wasm32-wasip1. Each call receives a fresh sandbox.
pub use serde_json::{json, Value};
use std::io;

pub fn serve(handler: impl FnOnce(&Value) -> Result<Value, String>) {
    let v = serde_json::from_reader(io::stdin().lock()).map_err(|e| e.to_string());
    let result = v.and_then(|ctx| handler(&ctx)).unwrap_or_else(|e| json!({"error": e}));
    serde_json::to_writer(io::stdout().lock(), &result).expect("write hook response");
}
