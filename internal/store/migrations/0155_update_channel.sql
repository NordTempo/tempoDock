-- Which releases the control plane is offered (ADR 2026-12-12-nightly-
-- channel): 'stable' only releases, 'nightly' pre-releases too.
ALTER TABLE platform_settings ADD COLUMN update_channel TEXT NOT NULL DEFAULT 'stable'
    CHECK (update_channel IN ('stable', 'nightly'));
