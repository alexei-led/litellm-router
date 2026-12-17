BEGIN;
INSERT INTO "LiteLLM_TeamTable" (team_id, admins, members, models, max_budget)
VALUES ('team-t2', '{}', '{stub-user}', '{router/auto,route-small,route-big,route-other}', 100)
ON CONFLICT (team_id) DO UPDATE SET
  admins = EXCLUDED.admins, members = EXCLUDED.members,
  models = EXCLUDED.models, max_budget = EXCLUDED.max_budget;
INSERT INTO "LiteLLM_UserTable" (user_id, teams, models, user_role)
VALUES ('stub-user', '{team-t2}', '{}', 'internal_user')
ON CONFLICT (user_id) DO UPDATE SET
  teams = EXCLUDED.teams, models = EXCLUDED.models, user_role = EXCLUDED.user_role;
INSERT INTO "LiteLLM_TeamMembership" (user_id, team_id, budget_id)
VALUES ('stub-user', 'team-t2', NULL)
ON CONFLICT (user_id, team_id) DO UPDATE SET budget_id = EXCLUDED.budget_id;
COMMIT;
