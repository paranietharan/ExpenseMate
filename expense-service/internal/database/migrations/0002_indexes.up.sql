CREATE INDEX IF NOT EXISTS idx_expenses_payer_id ON expenses (payer_id);
CREATE INDEX IF NOT EXISTS idx_expenses_creator_id ON expenses (creator_id);
CREATE INDEX IF NOT EXISTS idx_expenses_created_at_desc ON expenses (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_expense_splits_user_id ON expense_splits (user_id);
CREATE INDEX IF NOT EXISTS idx_settlements_payer_id ON settlements (payer_id);
CREATE INDEX IF NOT EXISTS idx_settlements_payee_id ON settlements (payee_id);
CREATE INDEX IF NOT EXISTS idx_user_settings_email ON user_settings (email);
