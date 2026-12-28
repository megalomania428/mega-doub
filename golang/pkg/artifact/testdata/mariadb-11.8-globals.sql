-- editorconfig-checker-disable-file
/* tsqllint-disable */
-- jscpd:ignore-start
-- cspell:ignore tsqllint
-- Accounts, grants and default roles of the server.
-- Load this file after the dumps of the databases: a grant on a table, a column
-- or a routine needs the object. The rows below load with utf8mb4 and an empty
-- sql_mode.
SET NAMES utf8mb4;
SET SESSION sql_mode = '';

-- Accounts
CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED BY PASSWORD '*37199E771DF4165C6FC72CC4EED84B1ACC71CDFA';
CREATE USER IF NOT EXISTS `backup`@`%` IDENTIFIED BY PASSWORD '*8412AC1FC908A07F4B5530EF2962F358B27671CE';
CREATE USER IF NOT EXISTS `root`@`%` IDENTIFIED BY PASSWORD '*6F0388D32FF0CDF596BAEFF476D00BE81A140BC8';

-- Grants
GRANT USAGE ON *.* TO `app`@`%` IDENTIFIED BY PASSWORD '*37199E771DF4165C6FC72CC4EED84B1ACC71CDFA';
GRANT SELECT ON `it_globals`.* TO `app`@`%`;
GRANT SELECT, RELOAD, PROCESS, SHOW DATABASES, LOCK TABLES, BINLOG MONITOR, SHOW VIEW, EVENT, TRIGGER ON *.* TO `backup`@`%` IDENTIFIED BY PASSWORD '*8412AC1FC908A07F4B5530EF2962F358B27671CE';
GRANT ALL PRIVILEGES ON *.* TO `root`@`%` IDENTIFIED BY PASSWORD '*6F0388D32FF0CDF596BAEFF476D00BE81A140BC8' WITH GRANT OPTION;
GRANT PROXY ON ``@`%` TO `root`@`%` WITH GRANT OPTION;

-- Default roles

-- Dump completed
