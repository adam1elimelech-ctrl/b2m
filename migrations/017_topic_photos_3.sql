-- the remaining topic photos (AI made); housing gets a realistic photo instead of the drawing
update civic_items set image_url = '/assets/topics/ai-' || id || '.jpg'
where kind = 'news' and image_url is null and id in (6498, 6497, 6496, 2956, 2955, 2954, 2953, 2952, 2951, 2950, 2949, 2946,
  2945, 2944, 2943, 2942, 2941, 2940, 2939, 2938, 2937, 2936, 2935, 2931);
update civic_items set image_url = '/assets/topics/ai-6510.jpg'
where id = 6510 and image_url = '/assets/topics/housing-negev.jpg';
