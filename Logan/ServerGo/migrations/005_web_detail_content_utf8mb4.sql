-- Web SDK content can include supplementary Unicode characters (e.g. emoji).
ALTER TABLE web_detail
  MODIFY COLUMN content MEDIUMTEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci
  NOT NULL COMMENT '日志内容';
