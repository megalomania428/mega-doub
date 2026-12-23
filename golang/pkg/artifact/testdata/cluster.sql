-- editorconfig-checker-disable-file
/* tsqllint-disable */
-- jscpd:ignore-start
-- cspell:ignore testkey pgdg xmloption BYPASSRLS tsqllint
--
-- PostgreSQL database cluster dump
--

\restrict testkey

SET default_transaction_read_only = off;

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

--
-- Roles
--

CREATE ROLE postgres;
ALTER ROLE postgres WITH SUPERUSER INHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS;

--
-- User Configurations
--








\unrestrict testkey

--
-- Databases
--

--
-- Database "template1" dump
--

\connect template1

--
-- PostgreSQL database dump
--

\restrict testkey

-- Dumped from database version 18.7 (Debian 18.7-1.pgdg13+5)
-- Dumped by pg_dump version 18.7 (Debian 18.7-1.pgdg13+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- PostgreSQL database dump complete
--

\unrestrict testkey

--
-- Database "app" dump
--

--
-- PostgreSQL database dump
--

\restrict testkey

-- Dumped from database version 18.7 (Debian 18.7-1.pgdg13+5)
-- Dumped by pg_dump version 18.7 (Debian 18.7-1.pgdg13+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: app; Type: DATABASE; Schema: -; Owner: postgres
--

CREATE DATABASE app WITH TEMPLATE = template0 ENCODING = 'UTF8' LOCALE_PROVIDER = libc LOCALE = 'en_US.utf8';


ALTER DATABASE app OWNER TO postgres;

\unrestrict testkey
\connect app
\restrict testkey

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: items; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.items (
    id integer NOT NULL,
    name text NOT NULL
);


ALTER TABLE public.items OWNER TO postgres;

--
-- Name: notes; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.notes (
    id integer,
    body text
);


ALTER TABLE public.notes OWNER TO postgres;

--
-- Data for Name: items; Type: TABLE DATA; Schema: public; Owner: postgres
--

COPY public.items (id, name) FROM stdin;
1	item 1
2	item 2
3	item 3
4	item 4
5	item 5
6	item 6
7	item 7
8	item 8
9	item 9
10	item 10
11	item 11
12	item 12
13	item 13
14	item 14
15	item 15
16	item 16
17	item 17
18	item 18
19	item 19
20	item 20
21	item 21
22	item 22
23	item 23
24	item 24
25	item 25
26	item 26
27	item 27
28	item 28
29	item 29
30	item 30
31	item 31
32	item 32
33	item 33
34	item 34
35	item 35
36	item 36
37	item 37
38	item 38
39	item 39
40	item 40
41	item 41
42	item 42
43	item 43
44	item 44
45	item 45
46	item 46
47	item 47
48	item 48
49	item 49
50	item 50
51	item 51
52	item 52
53	item 53
54	item 54
55	item 55
56	item 56
57	item 57
58	item 58
59	item 59
60	item 60
61	item 61
62	item 62
63	item 63
64	item 64
65	item 65
66	item 66
67	item 67
68	item 68
69	item 69
70	item 70
71	item 71
72	item 72
73	item 73
74	item 74
75	item 75
76	item 76
77	item 77
78	item 78
79	item 79
80	item 80
81	item 81
82	item 82
83	item 83
84	item 84
85	item 85
86	item 86
87	item 87
88	item 88
89	item 89
90	item 90
91	item 91
92	item 92
93	item 93
94	item 94
95	item 95
96	item 96
97	item 97
98	item 98
99	item 99
100	item 100
101	item 101
102	item 102
103	item 103
104	item 104
105	item 105
106	item 106
107	item 107
108	item 108
109	item 109
110	item 110
111	item 111
112	item 112
113	item 113
114	item 114
115	item 115
116	item 116
117	item 117
118	item 118
119	item 119
120	item 120
121	item 121
122	item 122
123	item 123
124	item 124
125	item 125
126	item 126
127	item 127
128	item 128
129	item 129
130	item 130
131	item 131
132	item 132
133	item 133
134	item 134
135	item 135
136	item 136
137	item 137
138	item 138
139	item 139
140	item 140
141	item 141
142	item 142
143	item 143
144	item 144
145	item 145
146	item 146
147	item 147
148	item 148
149	item 149
150	item 150
151	item 151
152	item 152
153	item 153
154	item 154
155	item 155
156	item 156
157	item 157
158	item 158
159	item 159
160	item 160
161	item 161
162	item 162
163	item 163
164	item 164
165	item 165
166	item 166
167	item 167
168	item 168
169	item 169
170	item 170
171	item 171
172	item 172
173	item 173
174	item 174
175	item 175
176	item 176
177	item 177
178	item 178
179	item 179
180	item 180
181	item 181
182	item 182
183	item 183
184	item 184
185	item 185
186	item 186
187	item 187
188	item 188
189	item 189
190	item 190
191	item 191
192	item 192
193	item 193
194	item 194
195	item 195
196	item 196
197	item 197
198	item 198
199	item 199
200	item 200
201	item 201
202	item 202
203	item 203
204	item 204
205	item 205
206	item 206
207	item 207
208	item 208
209	item 209
210	item 210
211	item 211
212	item 212
213	item 213
214	item 214
215	item 215
216	item 216
217	item 217
218	item 218
219	item 219
220	item 220
221	item 221
222	item 222
223	item 223
224	item 224
225	item 225
226	item 226
227	item 227
228	item 228
229	item 229
230	item 230
231	item 231
232	item 232
233	item 233
234	item 234
235	item 235
236	item 236
237	item 237
238	item 238
239	item 239
240	item 240
241	item 241
242	item 242
243	item 243
244	item 244
245	item 245
246	item 246
247	item 247
248	item 248
249	item 249
250	item 250
251	item 251
252	item 252
253	item 253
254	item 254
255	item 255
256	item 256
257	item 257
258	item 258
259	item 259
260	item 260
261	item 261
262	item 262
263	item 263
264	item 264
265	item 265
266	item 266
267	item 267
268	item 268
269	item 269
270	item 270
271	item 271
272	item 272
273	item 273
274	item 274
275	item 275
276	item 276
277	item 277
278	item 278
279	item 279
280	item 280
281	item 281
282	item 282
283	item 283
284	item 284
285	item 285
286	item 286
287	item 287
288	item 288
289	item 289
290	item 290
291	item 291
292	item 292
293	item 293
294	item 294
295	item 295
296	item 296
297	item 297
298	item 298
299	item 299
300	item 300
\.


--
-- Data for Name: notes; Type: TABLE DATA; Schema: public; Owner: postgres
--

COPY public.notes (id, body) FROM stdin;
1	first note
2	second note
\.


--
-- Name: 16399; Type: BLOB METADATA; Schema: -; Owner: postgres
--

SELECT pg_catalog.lo_create('16399');

ALTER LARGE OBJECT 16399 OWNER TO postgres;

--
-- Data for Name: 16399; Type: BLOBS; Schema: -; Owner: postgres
--

BEGIN;

SELECT pg_catalog.lo_open('16399', 131072);
SELECT pg_catalog.lo_close(0);

COMMIT;

--
-- Name: items items_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.items
    ADD CONSTRAINT items_pkey PRIMARY KEY (id);


--
-- PostgreSQL database dump complete
--

\unrestrict testkey

--
-- Database "postgres" dump
--

\connect postgres

--
-- PostgreSQL database dump
--

\restrict testkey

-- Dumped from database version 18.7 (Debian 18.7-1.pgdg13+5)
-- Dumped by pg_dump version 18.7 (Debian 18.7-1.pgdg13+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- PostgreSQL database dump complete
--

\unrestrict testkey

--
-- PostgreSQL database cluster dump complete
--

