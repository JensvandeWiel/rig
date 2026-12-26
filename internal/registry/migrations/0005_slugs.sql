-- The name a worktree has within its project; empty for the main checkout.
ALTER TABLE records ADD COLUMN slug TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX instance_slugs ON records (project, slug) WHERE project <> '' AND slug <> '';
