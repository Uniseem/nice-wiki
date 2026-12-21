-- schemaVersion 9：回答输出上限默认值从1500提到4000；管理员改过的值不动。
UPDATE qa_policy SET policy_json=json_set(policy_json,'$.maximumOutputTokens',4000) WHERE json_extract(policy_json,'$.maximumOutputTokens')=1500;
