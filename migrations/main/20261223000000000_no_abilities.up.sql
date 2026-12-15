-- Abilities are gone: the Front hands the brain anything that needs doing,
-- and the brain decides how (docs/front.md).
DELETE FROM resources WHERE kind = 'ability';
