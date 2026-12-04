// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

#[cfg(not(windows))]
mod linux;
#[cfg(windows)]
mod windows;
mod wire;

#[cfg(not(windows))]
pub(super) use linux::{open, serve};
#[cfg(windows)]
pub(super) use windows::{open, serve};
