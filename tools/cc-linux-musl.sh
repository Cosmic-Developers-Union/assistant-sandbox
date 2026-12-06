#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Cargo C dependencies can pass a Rust target triple. Use Zig's triple for the final target.
exec zig cc "$@" -target x86_64-linux-musl
