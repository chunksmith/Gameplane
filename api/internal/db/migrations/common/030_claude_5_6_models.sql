UPDATE ai_conversations SET model = 'claude-opus-5-6' WHERE model = 'claude-opus-5-5';
UPDATE ai_conversations SET model = 'claude-sonnet-5-6' WHERE model = 'claude-sonnet-5-5';
UPDATE ai_conversations SET model = 'claude-fable-5-2' WHERE model = 'claude-fable-5-1';
UPDATE user_preferences SET assistant_model = 'claude-opus-5-6' WHERE assistant_model = 'claude-opus-5-5';
UPDATE user_preferences SET assistant_model = 'claude-sonnet-5-6' WHERE assistant_model = 'claude-sonnet-5-5';
UPDATE user_preferences SET assistant_model = 'claude-fable-5-2' WHERE assistant_model = 'claude-fable-5-1';
UPDATE config SET value = REPLACE(REPLACE(REPLACE(value,
    '"defaultModel":"claude-opus-5-5"', '"defaultModel":"claude-opus-5-6"'),
    '"defaultModel":"claude-sonnet-5-5"', '"defaultModel":"claude-sonnet-5-6"'),
    '"defaultModel":"claude-fable-5-1"', '"defaultModel":"claude-fable-5-2"')
WHERE key = 'ai';
